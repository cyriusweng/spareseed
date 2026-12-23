package main

// What the user chose, and the short log of what the background keeper did.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// settings is what the user chose on the page or with `start`.
type settings struct {
	GB          float64 `json:"gb"`
	Dir         string  `json:"dir"`
	Mode        string  `json:"mode"`
	AutoStart   bool    `json:"autostart"`
	KeepStalled bool    `json:"keep_stalled"`
	Enabled     bool    `json:"enabled"`
	// DeadChoice records the answer to "do you also want to hold dead torrents?": "", "yes" or "no".
	DeadChoice  string  `json:"dead_choice,omitempty"`
	DeadGB      float64 `json:"dead_gb,omitempty"`
	SourceURL   string  `json:"source_url,omitempty"`
	TrackersURL string  `json:"trackers_url,omitempty"`
	WebUIURL    string  `json:"webui_url,omitempty"`
}

func settingsPath() string {
	return filepath.Join(cacheDir(), "settings.json")
}

func loadSettings() (settings, error) {
	s := settings{Mode: "balanced"}
	data, err := os.ReadFile(settingsPath())
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, fmt.Errorf("设置文件坏了（%s）：%w", settingsPath(), err)
	}
	if s.Mode == "" {
		s.Mode = "balanced"
	}
	return s, nil
}

func saveSettings(s settings) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cacheDir(), 0o700); err != nil {
		return err
	}
	return writeAtomic(settingsPath(), data, 0o600)
}

type logLine struct {
	Time string `json:"time"`
	Text string `json:"text"`
}

const logKeep = 200

// logger keeps the last lines in memory for the page and appends them to a file.
type logger struct {
	mu    sync.Mutex
	lines []logLine
}

func logPath() string {
	return filepath.Join(cacheDir(), "spareseed.log")
}

// newLogger starts from the tail of the log file, so the page can show earlier runs too.
func newLogger() *logger {
	l := &logger{lines: []logLine{}}
	data, err := os.ReadFile(logPath())
	if err != nil {
		return l
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if stamp, text, ok := strings.Cut(line, " "); ok && stamp != "" {
			l.lines = append(l.lines, logLine{Time: stamp, Text: text})
		}
	}
	if len(l.lines) > logKeep {
		l.lines = l.lines[len(l.lines)-logKeep:]
	}
	return l
}

// add records one line with the local time, in memory and in the log file.
func (l *logger) add(format string, args ...any) {
	line := logLine{Time: time.Now().Format("2006-01-02 15:04"), Text: fmt.Sprintf(format, args...)}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, line)
	if len(l.lines) > logKeep {
		l.lines = l.lines[len(l.lines)-logKeep:]
	}
	f, err := os.OpenFile(logPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %s\n", line.Time, strings.ReplaceAll(line.Text, "\n", " "))
}

func (l *logger) recent() []logLine {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}
