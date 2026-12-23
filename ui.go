package main

// The page the user sees: a tiny web server on loopback, opened in the default browser.
//
// Every API call must carry the token from the page's address, and the Host header must be the
// loopback address, so another web page cannot drive qBittorrent through this program.

import (
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

//go:embed ui/index.html
var indexHTML string

type instanceInfo struct {
	PID   int    `json:"pid"`
	Port  int    `json:"port"`
	Token string `json:"token"`
}

func instancePath() string {
	return filepath.Join(cacheDir(), "instance.json")
}

func (i instanceInfo) url() string {
	return fmt.Sprintf("http://127.0.0.1:%d/?t=%s", i.Port, i.Token)
}

// findInstance returns the spareseed that is already running, or nil.
func findInstance() *instanceInfo {
	data, err := os.ReadFile(instancePath())
	if err != nil {
		return nil
	}
	var info instanceInfo
	if json.Unmarshal(data, &info) != nil || !processExists(info.PID) {
		return nil
	}
	c := newClient(fmt.Sprintf("http://127.0.0.1:%d", info.Port))
	req, err := http.NewRequest(http.MethodGet, c.base+"/api/ping", nil)
	if err != nil {
		return nil
	}
	req.Header.Set("X-Spareseed", info.Token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	return &info
}

func randomToken() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

type server struct {
	token string
	port  int
	log   *logger
	k     *keeper
	quit  chan struct{}
}

// state is everything the page shows, in one answer.
type state struct {
	ClientOK        bool          `json:"client_ok"`
	ClientNote      string        `json:"client_note,omitempty"`
	Version         string        `json:"version,omitempty"`
	Checks          []check       `json:"checks"`
	Settings        settings      `json:"settings"`
	NextRun         string        `json:"next_run,omitempty"`
	SuggestedDir    string        `json:"suggested_dir"`
	FreeGB          float64       `json:"free_gb"`
	Torrents        []torrentInfo `json:"torrents"`
	DeadCount       int           `json:"dead_count"`
	DeadAllowanceGB float64       `json:"dead_allowance_gb"`
	DeadUsedGB      float64       `json:"dead_used_gb"`
	TotalGB         float64       `json:"total_gb"`
	Stalled         int           `json:"stalled"`
	SpentGB         float64       `json:"spent_gb"`
	RemainingGB     float64       `json:"remaining_gb"`
	Log             []logLine     `json:"log"`
}

func (s *server) buildState() state {
	st := state{Checks: []check{}, Torrents: []torrentInfo{}, Log: s.log.recent()}
	var err error
	if st.Settings, err = loadSettings(); err != nil {
		st.ClientNote = err.Error()
		return st
	}
	if st.Settings.Enabled {
		st.NextRun = s.k.nextRun().Format("15:04")
	}
	c := newClient(clientURL(st.Settings))
	if version, checks, err := doctor(c); err != nil {
		st.ClientNote = "连不上 qBittorrent 的控制接口"
	} else {
		st.ClientOK, st.Version, st.Checks = true, version, checks
		ledger, ledgerErr := loadLedger()
		main, mainErr := spentGB(c, ledger)
		dead, listErr := c.torrentsIn(deadCategory)
		rescue, sizeErr := reservedGB(deadCategory, dead, ledger)
		st.DeadAllowanceGB = deadAllowance(st.Settings)
		st.DeadCount = len(dead)
		for _, t := range dead {
			st.DeadUsedGB += float64(t.Completed) / gib
		}
		if ledgerErr != nil || mainErr != nil || listErr != nil || sizeErr != nil {
			st.ClientNote = "有种子大小未知或账本读取失败，暂停补种。"
		}
		st.SpentGB = main + rescue
		st.RemainingGB = math.Max(st.Settings.GB-st.SpentGB, 0)
		if view, err := status(c, category); err == nil {
			st.Torrents, st.TotalGB, st.Stalled = view.Torrents, view.TotalGB, view.Stalled
		}
	}
	folder := st.Settings.Dir
	if folder == "" {
		folder, _ = suggestDir()
		st.SuggestedDir = folder
	}
	if free, err := freeBytes(nearestExisting(folder)); err == nil {
		st.FreeGB = float64(free) / gib
	}
	return st
}

// nearestExisting walks up until a folder that exists, for asking the disk how much is left.
func nearestExisting(dir string) string {
	for {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir
		}
		dir = parent
	}
}

// suggestDir proposes a folder on the disk with the most free space.
func suggestDir() (string, float64) {
	home, _ := os.UserHomeDir()
	candidates := append([]string{home}, driveRoots()...)
	candidates = append(candidates, extraRoots()...)
	best, bestFree := home, float64(0)
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if free, err := freeBytes(c); err == nil && float64(free)/gib > bestFree {
			best, bestFree = c, float64(free)/gib
		}
	}
	return filepath.Join(best, "spareseed"), bestFree
}

func writeJSON(w http.ResponseWriter, out any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(out)
}

// guard lets a call through only with our token and the loopback Host header.
func (s *server) guard(w http.ResponseWriter, r *http.Request) bool {
	if r.Host != fmt.Sprintf("127.0.0.1:%d", s.port) || r.Header.Get("X-Spareseed") != s.token {
		http.Error(w, "拒绝访问", http.StatusForbidden)
		return false
	}
	return true
}

func readBody(r *http.Request, out any) error {
	data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

type form struct {
	GB          float64 `json:"gb"`
	Dir         string  `json:"dir"`
	Mode        string  `json:"mode"`
	AutoStart   bool    `json:"autostart"`
	KeepStalled bool    `json:"keep_stalled"`
	RemoveAuto  bool    `json:"remove_autostart"`
	Answer      string  `json:"answer"`
	Port        int     `json:"port"`
	TrackersURL string  `json:"trackers_url"`
	DeadGB      float64 `json:"dead_gb"`
}

// start saves the choices, applies a first plan and registers autostart. The lock is already held.
func (s *server) start(in form) error {
	current, _ := loadSettings()
	current.GB, current.Mode, current.AutoStart, current.KeepStalled = in.GB, in.Mode, in.AutoStart, in.KeepStalled
	current.DeadGB = in.DeadGB
	if in.Answer == "yes" || in.Answer == "no" {
		current.DeadChoice = in.Answer
	}
	if current.Mode == "" {
		current.Mode = "balanced"
	}
	if in.TrackersURL != "" {
		current.TrackersURL = in.TrackersURL
	}
	dir, err := prepareFolder(in.Dir)
	if err != nil {
		return err
	}
	current.Dir = dir
	if err := checkBudget(dir, current.GB); err != nil {
		return err
	}
	if current.AutoStart {
		exe, err := os.Executable()
		if err == nil {
			if err := enableAutostart(exe); err != nil {
				return fmt.Errorf("开机自启没设置成功，其他照常：%v", err)
			}
		}
	} else if err := disableAutostart(); err != nil {
		return fmt.Errorf("取消开机自启没成功：%v", err)
	}
	current.Enabled = true
	if err := saveSettings(current); err != nil {
		return err
	}
	c := newClient(clientURL(current))
	p, err := makePlan(c, sourceURL(current), current, 0)
	if err != nil {
		return err
	}
	if err := applyPlan(c, p, current); err != nil {
		return err
	}
	s.log.add("开始了：预算 %.0f GB，放在 %s；这次加了 %d 个种子", current.GB, current.Dir, len(p.Torrents))
	s.k.nudge(false)
	return nil
}

func (s *server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, indexHTML)
	})
	mux.HandleFunc("GET /api/ping", func(w http.ResponseWriter, r *http.Request) {
		if !s.guard(w, r) {
			return
		}
		_, _ = io.WriteString(w, "pong")
	})
	// run holds the keeper off while a call changes the client or the ledger.
	run := func(w http.ResponseWriter, r *http.Request, fn func(in form) (any, error)) {
		if !s.guard(w, r) {
			return
		}
		s.k.mu.Lock()
		defer s.k.mu.Unlock()
		var in form
		if r.Method == http.MethodPost {
			if err := readBody(r, &in); err != nil {
				writeJSON(w, map[string]any{"error": "请求看不懂：" + err.Error()})
				return
			}
		}
		out, err := fn(in)
		if err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, out)
	}
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		run(w, r, func(form) (any, error) { return s.buildState(), nil })
	})
	mux.HandleFunc("POST /api/setup", func(w http.ResponseWriter, r *http.Request) {
		run(w, r, func(in form) (any, error) {
			if in.Port == 0 {
				in.Port = defaultPort
			}
			result, err := setupWebUI("", in.Port)
			if err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "settings_path": result.SettingsPath,
				"new_password": result.NewPassword, "password_path": result.PasswordPath}, nil
		})
	})
	mux.HandleFunc("POST /api/plan", func(w http.ResponseWriter, r *http.Request) {
		run(w, r, func(in form) (any, error) {
			dir, err := prepareFolder(in.Dir)
			if err != nil {
				return nil, err
			}
			if err := checkBudget(dir, in.GB); err != nil {
				return nil, err
			}
			s0, _ := loadSettings()
			s0.GB, s0.Dir, s0.Mode = in.GB, dir, in.Mode
			s0.DeadGB = in.DeadGB
			if in.Answer == "yes" || in.Answer == "no" {
				s0.DeadChoice = in.Answer
			}
			if s0.Mode == "" {
				s0.Mode = "balanced"
			}
			p, err := makePlan(newClient(clientURL(s0)), sourceURL(s0), s0, 0)
			if err != nil {
				return nil, err
			}
			return map[string]any{"plan": p}, nil
		})
	})
	mux.HandleFunc("POST /api/start", func(w http.ResponseWriter, r *http.Request) {
		run(w, r, func(in form) (any, error) {
			if err := s.start(in); err != nil {
				return nil, err
			}
			return map[string]any{"state": s.buildState()}, nil
		})
	})
	mux.HandleFunc("POST /api/resume", func(w http.ResponseWriter, r *http.Request) {
		run(w, r, func(form) (any, error) {
			cur, err := loadSettings()
			if err != nil {
				return nil, err
			}
			cur.Enabled = true
			if err := saveSettings(cur); err != nil {
				return nil, err
			}
			s.log.add("恢复了自动运行")
			s.k.nudge(true)
			return map[string]any{"state": s.buildState()}, nil
		})
	})
	mux.HandleFunc("POST /api/stop", func(w http.ResponseWriter, r *http.Request) {
		run(w, r, func(in form) (any, error) {
			cur, err := loadSettings()
			if err != nil {
				return nil, err
			}
			cur.Enabled = false
			if err := saveSettings(cur); err != nil {
				return nil, err
			}
			if in.RemoveAuto {
				if err := disableAutostart(); err != nil {
					return nil, err
				}
			}
			s.log.add("暂停了自动运行，已经在下载或做种的种子不受影响")
			return map[string]any{"state": s.buildState()}, nil
		})
	})
	mux.HandleFunc("POST /api/dead", func(w http.ResponseWriter, r *http.Request) {
		run(w, r, func(in form) (any, error) {
			if in.Answer != "yes" && in.Answer != "no" {
				return nil, errors.New("回答只能是 yes 或 no")
			}
			cur, err := loadSettings()
			if err != nil {
				return nil, err
			}
			firstYes := in.Answer == "yes" && cur.DeadChoice != "yes"
			cur.DeadChoice = in.Answer
			if in.DeadGB > 0 {
				cur.DeadGB = in.DeadGB
			}
			if err := saveSettings(cur); err != nil {
				return nil, err
			}
			if firstYes {
				s.log.add("答应了帮忙挂着没人做种的种子")
			}
			s.k.nudge(in.Answer == "yes")
			return map[string]any{"state": s.buildState()}, nil
		})
	})
	mux.HandleFunc("POST /api/quit", func(w http.ResponseWriter, r *http.Request) {
		run(w, r, func(in form) (any, error) {
			if in.RemoveAuto {
				if err := disableAutostart(); err != nil {
					return nil, err
				}
			}
			time.AfterFunc(300*time.Millisecond, func() { close(s.quit) })
			return map[string]any{"ok": true}, nil
		})
	})
	return mux
}

// runUI is the program without arguments: the page, the keeper, and one instance at a time.
func runUI(openPage bool) error {
	if running := findInstance(); running != nil {
		if openPage {
			return openBrowser(running.url())
		}
		return nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	token, err := randomToken()
	if err != nil {
		return err
	}
	log := newLogger()
	s := &server{token: token, port: port, log: log, k: newKeeper(log), quit: make(chan struct{})}
	info := instanceInfo{PID: os.Getpid(), Port: port, Token: token}
	if data, err := json.Marshal(info); err == nil {
		if os.MkdirAll(cacheDir(), 0o700) == nil {
			_ = writeAtomic(instancePath(), data, 0o600)
		}
	}
	httpServer := &http.Server{Handler: s.routes()}
	go s.k.run()
	go func() { _ = httpServer.Serve(ln) }()
	fmt.Println("spareseed 正在运行，页面：", info.url())
	if openPage {
		if err := openBrowser(info.url()); err != nil {
			fmt.Println("请在浏览器里打开这个地址：", info.url())
		}
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	select {
	case <-signals:
	case <-s.quit:
	}
	_ = httpServer.Close()
	_ = os.Remove(instancePath())
	return nil
}
