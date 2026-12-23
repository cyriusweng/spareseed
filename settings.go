package main

// Turn on qBittorrent's WebUI in its settings file, for a qBittorrent that is closed.
//
// These facts come from the qBittorrent 5.3.1 source: the main settings file is a flat INI file
// of key paths (WebUI/Enabled, WebUI/Port, ...); the desktop build refuses to start its WebUI
// without a password hash; and that hash is PBKDF2-HMAC-SHA512 stored as base64(salt):base64(key).
// While qBittorrent runs it holds a lock file next to the settings, so settings are only written
// when that lock is gone.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

const (
	passwordAlphabet = "23456789ABCDEFGHIJKLMNPQRSTUVWXYZabcdefghjkmnpqrstuvwxyz" // qBittorrent's own set
	pbkdf2Iterations = 100000                                                     // with a 16-byte salt and a 64-byte key, as in qBittorrent
	passwordKey      = "Password_PBKDF2"
)

var (
	managedKeys  = []string{"Address", "Enabled", "LocalHostAuth", "Port", passwordKey}
	managedLower = []string{"address", "enabled", "localhostauth", "port", "password_pbkdf2"}
)

type setupResult struct {
	SettingsPath string
	Port         int
	NewPassword  bool
	PasswordPath string
}

// settingsPathFor is where qBittorrent keeps its main settings file on that OS, or where it keeps
// it inside a custom profile given with --profile.
func settingsPathFor(goos, profileDir string) string {
	if profileDir != "" {
		name := "qBittorrent.conf"
		if goos == "windows" || goos == "darwin" {
			name = "qBittorrent.ini"
		}
		return filepath.Join(profileDir, "qBittorrent", "config", name)
	}
	home, _ := os.UserHomeDir()
	switch goos {
	case "windows":
		base := os.Getenv("APPDATA")
		if base == "" {
			base = home
		}
		return filepath.Join(base, "qBittorrent", "qBittorrent.ini")
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "qBittorrent", "qBittorrent.ini")
	default:
		base := os.Getenv("XDG_CONFIG_HOME")
		if base == "" {
			base = filepath.Join(home, ".config")
		}
		return filepath.Join(base, "qBittorrent", "qBittorrent.conf")
	}
}

// generatePassword returns a random WebUI password from the character set qBittorrent itself uses.
// shortcut: picking by modulo bends the odds slightly towards the first letters, which does not
// matter for a password that only this machine can use; use rejection sampling if that changes.
func generatePassword(length int) (string, error) {
	raw := make([]byte, length)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	out := make([]byte, length)
	for i, b := range raw {
		out[i] = passwordAlphabet[int(b)%len(passwordAlphabet)]
	}
	return string(out), nil
}

// pbkdf2SHA512 is PBKDF2 (RFC 8018) with HMAC-SHA512, written out so the build needs nothing newer
// than the Go version in go.mod.
func pbkdf2SHA512(password, salt []byte, iterations, keyLen int) []byte {
	prf := hmac.New(sha512.New, password)
	var out []byte
	counter := make([]byte, 4)
	for block := 1; len(out) < keyLen; block++ {
		prf.Reset()
		_, _ = prf.Write(salt)
		binary.BigEndian.PutUint32(counter, uint32(block))
		_, _ = prf.Write(counter)
		u := prf.Sum(nil)
		t := slices.Clone(u)
		for i := 1; i < iterations; i++ {
			prf.Reset()
			_, _ = prf.Write(u)
			u = prf.Sum(nil)
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

// storedHash is the stored form of a WebUI password: base64(salt):base64(key).
func storedHash(password string, salt []byte) string {
	key := pbkdf2SHA512([]byte(password), salt, pbkdf2Iterations, 64)
	return base64.StdEncoding.EncodeToString(salt) + ":" + base64.StdEncoding.EncodeToString(key)
}

type settingLine struct {
	section string // lower case; "" before the first heading
	key     string // lower case; "" for headings and lines without "="
	isHead  bool
	text    string
}

func settingLines(text string) []settingLine {
	var out []settingLine
	section := ""
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		stripped := strings.TrimSpace(line)
		if strings.HasPrefix(stripped, "[") {
			section = strings.ToLower(strings.Trim(stripped, "[]"))
			out = append(out, settingLine{section: section, isHead: true, text: line})
			continue
		}
		key, _, _ := strings.Cut(stripped, "=")
		out = append(out, settingLine{section: section, key: strings.ToLower(strings.TrimSpace(key)), text: line})
	}
	return out
}

// isManaged is true for one of our keys, written at the top of the file (WebUI\Key) or under
// [WebUI] (Key).
func isManaged(section, key string) bool {
	if section == "" && strings.HasPrefix(key, "webui\\") {
		return slices.Contains(managedLower, key[len("webui\\"):])
	}
	return section == "webui" && slices.Contains(managedLower, key)
}

// findStoredHash returns the WebUI password hash already in the settings text, or "".
func findStoredHash(text string) string {
	for _, line := range settingLines(text) {
		if line.key != "" && isManaged(line.section, line.key) && strings.HasSuffix(line.key, "password_pbkdf2") {
			_, value, _ := strings.Cut(line.text, "=")
			return strings.Trim(strings.TrimSpace(value), `"`)
		}
	}
	return ""
}

// mergeSettings returns the settings text with our WebUI keys in it, replacing any earlier copy of
// those keys. They are written once, right under the [WebUI] heading, which is created when the
// file has none. Every other line stays as it is.
func mergeSettings(text string, port int, stored string) string {
	block := []string{"Address=127.0.0.1", "Enabled=true", "LocalHostAuth=false",
		"Port=" + strconv.Itoa(port), passwordKey + `="` + stored + `"`}
	var kept []string
	placed := false
	for _, line := range settingLines(text) {
		if isManaged(line.section, line.key) {
			continue
		}
		kept = append(kept, line.text)
		if line.isHead && line.section == "webui" {
			kept = append(kept, block...)
			placed = true
		}
	}
	if !placed {
		if len(kept) > 0 {
			kept = append(kept, "")
		}
		kept = append(kept, "[WebUI]")
		kept = append(kept, block...)
	}
	return strings.TrimLeft(strings.Join(kept, "\n"), "\n") + "\n"
}

// isRunning is true while qBittorrent holds the lock file next to its settings. Its first line is
// the PID.
func isRunning(settingsPath string) bool {
	data, err := os.ReadFile(filepath.Join(filepath.Dir(settingsPath), "lockfile"))
	if err != nil {
		return false
	}
	first, _, _ := strings.Cut(string(data), "\n")
	pid, err := strconv.Atoi(strings.TrimSpace(first))
	if err != nil {
		return false
	}
	return processExists(pid)
}

// setupWebUI turns on the WebUI for this machine: loopback only, no login from this machine, and a
// random password unless one is set already. qBittorrent has to be closed while its settings change.
func setupWebUI(profileDir string, port int) (setupResult, error) {
	var result setupResult
	path := settingsPathFor(runtime.GOOS, profileDir)
	if isRunning(path) {
		return result, errors.New("qBittorrent 正开着。先把它完全关掉，再试一次。")
	}
	text := ""
	if data, err := os.ReadFile(path); err == nil {
		text = string(data)
	} else if !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	stored := findStoredHash(text)
	password := ""
	if stored == "" {
		var err error
		if password, err = generatePassword(20); err != nil {
			return result, err
		}
		salt := make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			return result, err
		}
		stored = storedHash(password, salt)
	}
	if text != "" {
		if err := os.WriteFile(path+".spareseed-backup", []byte(text), 0o600); err != nil {
			return result, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return result, err
	}
	if err := writeAtomic(path, []byte(mergeSettings(text, port, stored)), 0o600); err != nil {
		return result, fmt.Errorf("写不了 qBittorrent 的设置文件（%s）：%w", path, err)
	}
	result = setupResult{SettingsPath: path, Port: port, PasswordPath: passwordPath()}
	if password != "" {
		if err := os.MkdirAll(cacheDir(), 0o700); err != nil {
			return result, err
		}
		if err := writeAtomic(passwordPath(), []byte(password), 0o600); err != nil {
			return result, err
		}
		result.NewPassword = true
	}
	return result, nil
}
