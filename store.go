package main

// Where spareseed keeps its own state, with one folder per OS.

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const category = "spareseed"

// cacheDir is the folder for the cached source data, the ledger, the random seed and the WebUI password.
func cacheDir() string {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			base = home
		}
		return filepath.Join(base, "spareseed", "cache")
	case "darwin":
		return filepath.Join(home, "Library", "Caches", "spareseed")
	default:
		base := os.Getenv("XDG_CACHE_HOME")
		if base == "" {
			base = filepath.Join(home, ".cache")
		}
		return filepath.Join(base, "spareseed")
	}
}

// writeAtomic writes to a temporary file first, so a crash leaves the old file intact.
func writeAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func ledgerPath() string {
	return filepath.Join(cacheDir(), "ledger-"+category+".json")
}

// loadLedger returns the sizes of the torrents this tool added, keyed by hash. A missing ledger is
// empty; a damaged one is an error, because guessing it wrong would overspend the budget.
func loadLedger() (map[string]float64, error) {
	ledger := map[string]float64{}
	data, err := os.ReadFile(ledgerPath())
	if errors.Is(err, os.ErrNotExist) {
		return ledger, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &ledger); err != nil {
		return nil, fmt.Errorf("账本文件坏了（%s）：%w", ledgerPath(), err)
	}
	return ledger, nil
}

func saveLedger(ledger map[string]float64) error {
	data, err := json.MarshalIndent(ledger, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cacheDir(), 0o700); err != nil {
		return err
	}
	return writeAtomic(ledgerPath(), data, 0o600)
}

// installSeed is a stable random seed per install: each volunteer shuffles differently, and the
// same on every run.
func installSeed() (int64, error) {
	path := filepath.Join(cacheDir(), "seed")
	if data, err := os.ReadFile(path); err == nil {
		if n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); err == nil {
			return n, nil
		}
	}
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return 0, err
	}
	seed := int64(binary.LittleEndian.Uint64(buf[:]) >> 1)
	if err := os.MkdirAll(cacheDir(), 0o700); err != nil {
		return 0, err
	}
	if err := writeAtomic(path, []byte(strconv.FormatInt(seed, 10)), 0o600); err != nil {
		return 0, err
	}
	return seed, nil
}

func passwordPath() string {
	return filepath.Join(cacheDir(), "webui-password")
}
