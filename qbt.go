package main

// Talk to one qBittorrent over its WebUI API on loopback. Mechanism only: no selection rules here.
//
// The client needs its WebUI enabled and bound to 127.0.0.1. With localhost authentication off,
// no secret is needed on this machine. Every call answers with an HTTP status only, so a failure
// is a non-2xx status; callers confirm an add by reading the torrent list afterwards.
//
// qBittorrent 5 renamed pause/resume to stop/start and reports the state as stoppedDL.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultURL  = "http://127.0.0.1:7474"
	defaultPort = 7474
	tags        = "spareseed"
	httpTimeout = 15 * time.Second
)

// stalledStates are the client states in which a torrent makes no progress.
var stalledStates = map[string]bool{
	"metaDL": true, "stalledDL": true, "error": true, "missingFiles": true,
}

type httpError struct {
	status int
	path   string
}

func (e *httpError) Error() string {
	return fmt.Sprintf("%s 返回 HTTP %d", e.path, e.status)
}

type client struct {
	base string
	http *http.Client
}

func newClient(baseURL string) *client {
	return &client{strings.TrimRight(baseURL, "/"), &http.Client{Timeout: httpTimeout}}
}

// call GETs, or POSTs the form, and returns the response text.
func (c *client) call(path string, form url.Values) (string, error) {
	method, body := http.MethodGet, ""
	if form != nil {
		method, body = http.MethodPost, form.Encode()
	}
	req, err := http.NewRequest(method, c.base+"/api/v2"+path, strings.NewReader(body))
	if err != nil {
		return "", err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("连不上 qBittorrent（%s）：%w", path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &httpError{resp.StatusCode, path}
	}
	return string(data), nil
}

func (c *client) callJSON(path string, out any) error {
	body, err := c.call(path, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(body), out); err != nil {
		return fmt.Errorf("%s 返回的内容看不懂：%w", path, err)
	}
	return nil
}

func (c *client) version() (string, error) {
	body, err := c.call("/app/version", nil)
	return strings.TrimSpace(body), err
}

func (c *client) preferences() (map[string]any, error) {
	prefs := map[string]any{}
	err := c.callJSON("/app/preferences", &prefs)
	return prefs, err
}

func (c *client) setPreferences(prefs map[string]any) error {
	data, err := json.Marshal(prefs)
	if err != nil {
		return err
	}
	_, err = c.call("/app/setPreferences", url.Values{"json": {string(data)}})
	return err
}

// ensureCategory creates the category, or when it already exists (409), points it at the save folder.
func (c *client) ensureCategory(name, savePath string) error {
	form := url.Values{"category": {name}, "savePath": {savePath}}
	if _, err := c.call("/torrents/createCategory", form); err != nil {
		var status *httpError
		if !errors.As(err, &status) || status.status != http.StatusConflict {
			return err
		}
		_, err = c.call("/torrents/editCategory", form)
		return err
	}
	return nil
}

// add adds magnet links to a category. autoTMM makes each torrent follow its category, which is
// where the save folder lives. dlLimit caps each torrent's download speed in bytes per second;
// 0 leaves it unlimited.
func (c *client) add(magnets []string, category string, dlLimit int64) error {
	form := url.Values{
		"urls":     {strings.Join(magnets, "\n")},
		"category": {category},
		"tags":     {tags},
		"autoTMM":  {"true"},
	}
	if dlLimit > 0 {
		form.Set("dlLimit", fmt.Sprint(dlLimit))
	}
	_, err := c.call("/torrents/add", form)
	return err
}

type torrentInfo struct {
	Hash      string  `json:"hash"`
	Name      string  `json:"name"`
	Size      int64   `json:"size"`
	Completed int64   `json:"completed"`
	State     string  `json:"state"`
	Progress  float64 `json:"progress"`
	NumSeeds  int     `json:"num_seeds"`
	NumLeechs int     `json:"num_leechs"`
	Dlspeed   int64   `json:"dlspeed"`
	AddedOn   int64   `json:"added_on"`
}

// stopped reports a torrent the user or the keeper halted.
func (t torrentInfo) stopped() bool {
	return strings.HasPrefix(t.State, "stopped") || strings.HasPrefix(t.State, "paused")
}

// torrentsIn lists what the client holds in a category.
func (c *client) torrentsIn(category string) ([]torrentInfo, error) {
	list := []torrentInfo{}
	query := url.Values{"category": {category}}
	err := c.callJSON("/torrents/info?"+query.Encode(), &list)
	return list, err
}

func (c *client) setCategory(hashes []string, category string) error {
	_, err := c.call("/torrents/setCategory", url.Values{"hashes": {strings.Join(hashes, "|")}, "category": {category}})
	return err
}

// setStopped halts or starts torrents. qBittorrent 5 calls these stop and start.
func (c *client) setStopped(hashes []string, stopped bool) error {
	path := "/torrents/start"
	if stopped {
		path = "/torrents/stop"
	}
	_, err := c.call(path, url.Values{"hashes": {strings.Join(hashes, "|")}})
	return err
}

func (c *client) delete(hashes []string, withFiles bool) error {
	_, err := c.call("/torrents/delete", url.Values{
		"hashes":      {strings.Join(hashes, "|")},
		"deleteFiles": {fmt.Sprintf("%t", withFiles)},
	})
	return err
}
