package main

// The operations the page and the command line share: check the client, plan, apply, status.

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	gib          = float64(1 << 30) // the source's "GB" and the client's sizes are binary gigabytes
	maxTrackers  = 50
	deadCategory = "spareseed-dead"
	deadCap      = 100 // dead torrents held at once; each starts as a magnet and costs nothing until it finds data
)

var trackerSchemes = []string{"udp://", "http://", "https://", "wss://"}

// deadAllowance is the disk space dead torrents may take, on top of the main budget: a fifth of
// the budget and at least 5 GB, unless the user set a number.
func deadAllowance(s settings) float64 {
	if s.DeadGB > 0 {
		return s.DeadGB
	}
	return math.Max(5, math.Floor(s.GB/5))
}

type check struct {
	Label string `json:"label"`
	OK    bool   `json:"ok"`
}

// doctor checks the one thing the tool depends on and the settings that matter for long seeding.
func doctor(c *client) (string, []check, error) {
	version, err := c.version()
	if err != nil {
		return "", nil, err
	}
	prefs, err := c.preferences()
	if err != nil {
		return version, nil, err
	}
	address, _ := prefs["web_ui_address"].(string)
	checks := []check{
		{"控制接口只对本机开放", address == "127.0.0.1" || address == "localhost" || address == "::1"},
		{"不预先占满硬盘空间", prefs["preallocate_all"] == false},
		{"没设分享率上限", prefs["max_ratio_enabled"] == false},
		{"没设做种时间上限", prefs["max_seeding_time_enabled"] == false},
		{"DHT 开着", prefs["dht"] == true},
	}
	return version, checks, nil
}

// sourceURL is the configured swarm list or the default one.
func sourceURL(s settings) string {
	if s.SourceURL != "" {
		return s.SourceURL
	}
	return defaultSourceURL
}

// clientURL is the configured qBittorrent address or the default one.
func clientURL(s settings) string {
	if s.WebUIURL != "" {
		return s.WebUIURL
	}
	return defaultURL
}

type plan struct {
	SpentGB     float64   `json:"spent_gb"`
	RemainingGB float64   `json:"remaining_gb"`
	UsedGB      float64   `json:"used_gb"`
	Torrents    []torrent `json:"torrents"`
}

// spentGB is the budget already used: the planned sizes of the torrents this tool added that the
// client still holds. A magnet carries no size, so the client reports 0 until metadata arrives,
// which is why the ledger and the client list are both read.
func spentGB(c *client, ledger map[string]float64) (float64, error) {
	list, err := c.torrentsIn(category)
	if err != nil {
		return 0, err
	}
	present := map[string]bool{}
	for _, t := range list {
		present[t.Hash] = true
	}
	spent := 0.0
	for hash, size := range ledger {
		if present[hash] {
			spent += size
		}
	}
	return spent, nil
}

// makePlan works out what to add next: the budget minus what the client still holds.
// seedOverride 0 means the install's own seed.
func makePlan(c *client, source string, s settings, seedOverride int64) (plan, error) {
	p := plan{Torrents: []torrent{}}
	ledger, err := loadLedger()
	if err != nil {
		return p, err
	}
	spent, err := spentGB(c, ledger)
	if err != nil {
		return p, err
	}
	p.SpentGB, p.RemainingGB = spent, math.Max(s.GB-spent, 0)
	if s.GB-spent <= 0 {
		return p, nil
	}
	torrents, _, err := load(source, false)
	if err != nil {
		return p, err
	}
	seed := seedOverride
	if seed == 0 {
		if seed, err = installSeed(); err != nil {
			return p, err
		}
	}
	exclude := map[string]bool{}
	for hash := range ledger {
		exclude[hash] = true
	}
	chosen, used, err := choose(torrents, s.GB-spent, s.Mode, seed, exclude)
	if err != nil {
		return p, err
	}
	p.Torrents, p.UsedGB = chosen, used
	return p, nil
}

// applyPlan adds the plan's magnets and records them in the ledger.
func applyPlan(c *client, p plan, s settings) error {
	if len(p.Torrents) == 0 {
		return nil
	}
	if s.TrackersURL != "" {
		trackers, err := fetchTrackers(s.TrackersURL)
		if err != nil {
			return err
		}
		prefs := map[string]any{"add_trackers_enabled": true, "add_trackers": strings.Join(trackers, "\n")}
		if err := c.setPreferences(prefs); err != nil {
			return err
		}
	}
	if err := c.ensureCategory(category, s.Dir); err != nil {
		return err
	}
	magnets := make([]string, 0, len(p.Torrents))
	wanted := map[string]bool{}
	for _, t := range p.Torrents {
		magnets = append(magnets, t.Magnet)
		wanted[t.Hash] = true
	}
	if err := c.add(magnets, category, 0); err != nil {
		return err
	}
	// Magnets join the list asynchronously, so give the client a moment before judging the result.
	present := map[string]bool{}
	for range 10 {
		list, err := c.torrentsIn(category)
		if err != nil {
			return err
		}
		present = map[string]bool{}
		for _, t := range list {
			present[t.Hash] = true
		}
		if len(present) >= len(wanted) && containsAll(present, wanted) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	ledger, err := loadLedger()
	if err != nil {
		return err
	}
	added := 0
	for _, t := range p.Torrents {
		if present[t.Hash] {
			ledger[t.Hash] = t.SizeGB
			added++
		}
	}
	if err := saveLedger(ledger); err != nil {
		return err
	}
	if added < len(p.Torrents) {
		return fmt.Errorf("qBittorrent 只收下了 %d 个种子（一共 %d 个）", added, len(p.Torrents))
	}
	return nil
}

func containsAll(have, want map[string]bool) bool {
	for hash := range want {
		if !have[hash] {
			return false
		}
	}
	return true
}

// fetchTrackers returns tracker URLs from a plain list, dropping anything that is not a tracker line.
func fetchTrackers(url string) ([]string, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "spareseed/0.2")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("拿不到 tracker 列表：%w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var trackers []string
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		for _, scheme := range trackerSchemes {
			if strings.HasPrefix(line, scheme) {
				trackers = append(trackers, line)
				break
			}
		}
	}
	if len(trackers) == 0 {
		return nil, fmt.Errorf("%s 里没有 tracker", url)
	}
	if len(trackers) > maxTrackers {
		trackers = trackers[:maxTrackers]
	}
	return trackers, nil
}

type statusView struct {
	Torrents []torrentInfo `json:"torrents"`
	TotalGB  float64       `json:"total_gb"`
	Stalled  int           `json:"stalled"`
}

func status(c *client, category string) (statusView, error) {
	view := statusView{Torrents: []torrentInfo{}}
	list, err := c.torrentsIn(category)
	if err != nil {
		return view, err
	}
	sort.Slice(list, func(i, j int) bool { return list[i].AddedOn < list[j].AddedOn })
	for _, t := range list {
		view.TotalGB += float64(t.Size) / gib
		if stalledStates[t.State] {
			view.Stalled++
		}
	}
	view.Torrents = list
	return view, nil
}

// prepareFolder makes sure the folder exists and returns its absolute path.
func prepareFolder(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", fmt.Errorf("请填一个放文件的文件夹")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	switch {
	case err == nil && !info.IsDir():
		return "", fmt.Errorf("%s 不是文件夹", abs)
	case err == nil:
		return abs, nil
	case !os.IsNotExist(err):
		return "", err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return "", fmt.Errorf("建不了这个文件夹：%v", err)
	}
	return abs, nil
}

// checkBudget refuses a budget the disk cannot hold, with a little room to spare.
func checkBudget(dir string, gb float64) error {
	free, err := freeBytes(dir)
	if err != nil {
		return fmt.Errorf("查不到这块硬盘还剩多少空间：%v", err)
	}
	freeGB := float64(free) / gib
	if freeGB < gb*1.1 {
		return fmt.Errorf("这个文件夹所在的硬盘只剩 %.0f GB，放不下 %.0f GB。换一个文件夹，或者把数字改小", freeGB, gb)
	}
	return nil
}
