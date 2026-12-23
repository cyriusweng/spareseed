package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// useTempCache points the state folder at a fresh temporary folder for one test.
func useTempCache(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("LOCALAPPDATA", dir)
	t.Setenv("HOME", dir)
}

func TestPasswordHashMatchesAnIndependentImplementation(t *testing.T) {
	// Computed with Python's hashlib: PBKDF2-HMAC-SHA512, 100000 iterations, 16-byte salt, 64-byte key.
	const want = "AAECAwQFBgcICQoLDA0ODw==:wOK2bVd6CkN0cBkA5/0GcGBkHDeQ+rtioDJnBJcJEhSpepdW43yWm6loL/PH0RfVtgVVeCwaS/eKSYW6BexazQ=="
	salt := make([]byte, 16)
	for i := range salt {
		salt[i] = byte(i)
	}
	if got := storedHash("hunter2", salt); got != want {
		t.Fatalf("stored hash differs:\n got %s\nwant %s", got, want)
	}
}

func TestGeneratedPasswordUsesTheClientAlphabet(t *testing.T) {
	for range 20 {
		password, err := generatePassword(20)
		if err != nil || len(password) != 20 {
			t.Fatalf("password %q, err %v", password, err)
		}
		for _, c := range password {
			if !strings.ContainsRune(passwordAlphabet, c) {
				t.Fatalf("letter %q is outside the client's alphabet", c)
			}
		}
	}
}

func TestMergeSettingsWritesOneWebUIBlockAndKeepsTheRest(t *testing.T) {
	fresh := mergeSettings("", 7474, "salt:hash")
	wantFresh := "[WebUI]\nAddress=127.0.0.1\nEnabled=true\nLocalHostAuth=false\nPort=7474\nPassword_PBKDF2=\"salt:hash\"\n"
	if fresh != wantFresh {
		t.Fatalf("fresh file:\n%s", fresh)
	}
	old := "WebUI\\Enabled=true\nWebUI\\Port=8080\n\n[BitTorrent]\nSession\\Port=6881\n\n" +
		"[WebUI]\nEnabled=false\nPort=9090\nHTTPS\\Enabled=true\n\n[LegalNotice]\nAccepted=true\n"
	got := mergeSettings(old, 7474, "salt:hash")
	want := "[BitTorrent]\nSession\\Port=6881\n\n[WebUI]\nAddress=127.0.0.1\nEnabled=true\nLocalHostAuth=false\n" +
		"Port=7474\nPassword_PBKDF2=\"salt:hash\"\nHTTPS\\Enabled=true\n\n[LegalNotice]\nAccepted=true\n"
	if got != want {
		t.Fatalf("merged file:\n%s\nwant:\n%s", got, want)
	}
	if strings.Count(got, "[WebUI]") != 1 {
		t.Fatal("two WebUI headings would confuse the settings")
	}
}

func TestFindStoredHashReadsBothLayouts(t *testing.T) {
	if got := findStoredHash("WebUI\\Password_PBKDF2=\"a:b\"\n"); got != "a:b" {
		t.Fatalf("top level: %q", got)
	}
	if got := findStoredHash("[WebUI]\nEnabled=true\nPassword_PBKDF2=\"c:d\"\n"); got != "c:d" {
		t.Fatalf("section: %q", got)
	}
	if got := findStoredHash("[WebUI]\nEnabled=true\n"); got != "" {
		t.Fatalf("nothing stored: %q", got)
	}
}

func TestSettingsPathPerPlatform(t *testing.T) {
	cases := map[string][]string{
		"windows": {"qBittorrent", "qBittorrent.ini"},
		"darwin":  {"Library", "Application Support", "qBittorrent", "qBittorrent.ini"},
		"linux":   {"qBittorrent", "qBittorrent.conf"},
	}
	for goos, tail := range cases {
		got := settingsPathFor(goos, "")
		if !slices.Equal(strings.Split(got, string(filepath.Separator))[len(strings.Split(got, string(filepath.Separator)))-len(tail):], tail) {
			t.Errorf("%s: %s does not end with %v", goos, got, tail)
		}
	}
	if got := settingsPathFor("linux", "/p"); got != filepath.Join("/p", "qBittorrent", "config", "qBittorrent.conf") {
		t.Errorf("custom profile on linux: %s", got)
	}
	if got := settingsPathFor("darwin", "/p"); got != filepath.Join("/p", "qBittorrent", "config", "qBittorrent.ini") {
		t.Errorf("custom profile on darwin: %s", got)
	}
}

func TestSetupWritesSettingsAndKeepsAPasswordItDidNotSet(t *testing.T) {
	useTempCache(t)
	profile := t.TempDir()
	first, err := setupWebUI(profile, 7474)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(first.SettingsPath)
	if strings.Count(string(data), "[WebUI]") != 1 || !strings.Contains(string(data), "Port=7474") || !first.NewPassword {
		t.Fatalf("first setup wrote:\n%s", data)
	}
	saved, _ := os.ReadFile(passwordPath())
	if len(saved) != 20 {
		t.Fatalf("password file holds %q", saved)
	}
	second, err := setupWebUI(profile, 7475)
	if err != nil || second.NewPassword {
		t.Fatalf("second setup: %+v, %v", second, err)
	}
	after, _ := os.ReadFile(second.SettingsPath)
	if strings.Contains(string(after), "Port=7474") || findStoredHash(string(after)) != findStoredHash(string(data)) {
		t.Fatalf("second setup changed the port or the password:\n%s", after)
	}
	if _, err := os.Stat(second.SettingsPath + ".spareseed-backup"); err != nil {
		t.Fatal("the earlier settings file should be kept as a backup")
	}
}

// fakeQbt stands in for qBittorrent: it keeps the torrents of each category and records the calls.
type fakeQbt struct {
	mu         sync.Mutex
	categories map[string][]torrentInfo
	created    map[string]bool
	calls      []string
	deleted    map[string]bool // hash -> files deleted too
	now        int64
}

func newFakeQbt(t *testing.T) (*fakeQbt, *client) {
	f := &fakeQbt{categories: map[string][]torrentInfo{}, created: map[string]bool{},
		deleted: map[string]bool{}, now: time.Now().Unix()}
	srv := httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(srv.Close)
	return f, newClient(srv.URL)
}

func (f *fakeQbt) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api/v2")
	_ = r.ParseForm()
	f.calls = append(f.calls, path)
	ok := func() { _, _ = w.Write([]byte("Ok.")) }
	switch path {
	case "/app/version":
		_, _ = w.Write([]byte("v5.3.1"))
	case "/app/preferences":
		_ = json.NewEncoder(w).Encode(map[string]any{"web_ui_address": "127.0.0.1", "preallocate_all": false,
			"max_ratio_enabled": false, "max_seeding_time_enabled": false, "dht": true})
	case "/torrents/info":
		list := f.categories[r.Form.Get("category")]
		if list == nil {
			list = []torrentInfo{}
		}
		_ = json.NewEncoder(w).Encode(list)
	case "/torrents/createCategory":
		name := r.Form.Get("category")
		if f.created[name] {
			http.Error(w, "already there", http.StatusConflict)
			return
		}
		f.created[name] = true
		f.categories[name] = []torrentInfo{}
		ok()
	case "/torrents/editCategory":
		ok()
	case "/torrents/add":
		cat := r.Form.Get("category")
		for _, magnet := range strings.Split(r.Form.Get("urls"), "\n") {
			hash := magnet[strings.LastIndex(magnet, ":")+1:]
			f.categories[cat] = append(f.categories[cat], torrentInfo{Hash: hash, Name: hash[:8],
				State: "metaDL", AddedOn: f.now})
		}
		ok()
	case "/torrents/setCategory":
		for _, hash := range strings.Split(r.Form.Get("hashes"), "|") {
			for cat, list := range f.categories {
				for i, x := range list {
					if x.Hash == hash {
						f.categories[cat] = slices.Delete(list, i, i+1)
						f.categories[r.Form.Get("category")] = append(f.categories[r.Form.Get("category")], x)
					}
				}
			}
		}
		ok()
	case "/torrents/stop", "/torrents/start":
		state := "stoppedDL"
		if path == "/torrents/start" {
			state = "downloading"
		}
		for _, hash := range strings.Split(r.Form.Get("hashes"), "|") {
			f.each(hash, func(x *torrentInfo) { x.State = state })
		}
		ok()
	case "/torrents/delete":
		withFiles := r.Form.Get("deleteFiles") == "true"
		for _, hash := range strings.Split(r.Form.Get("hashes"), "|") {
			for cat, list := range f.categories {
				for i, x := range list {
					if x.Hash == hash {
						f.categories[cat] = slices.Delete(list, i, i+1)
						f.deleted[hash] = withFiles
					}
				}
			}
		}
		ok()
	default:
		http.Error(w, "unknown "+path, http.StatusNotFound)
	}
}

func (f *fakeQbt) each(hash string, fn func(*torrentInfo)) {
	for _, list := range f.categories {
		for i := range list {
			if list[i].Hash == hash {
				fn(&list[i])
			}
		}
	}
}

func (f *fakeQbt) hashesIn(cat string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, x := range f.categories[cat] {
		out = append(out, x.Hash)
	}
	return out
}

func (f *fakeQbt) called(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == path {
			n++
		}
	}
	return n
}

func TestApplyPlanAddsTorrentsAndRerunsThroughEditCategory(t *testing.T) {
	useTempCache(t)
	f, c := newFakeQbt(t)
	p := plan{Torrents: []torrent{mk(1, 1.5, 2, 1), mk(2, 2.5, 3, 1)}, UsedGB: 4}
	if err := applyPlan(c, p, settings{Dir: "/tmp/x"}); err != nil {
		t.Fatal(err)
	}
	if got := f.hashesIn(category); len(got) != 2 {
		t.Fatalf("client holds %v", got)
	}
	ledger, _ := loadLedger()
	if len(ledger) != 2 || ledger[mk(1, 1.5, 2, 1).Hash] != 1.5 {
		t.Fatalf("ledger holds %v", ledger)
	}
	if err := applyPlan(c, plan{Torrents: []torrent{mk(3, 1, 1, 0)}}, settings{Dir: "/tmp/x"}); err != nil {
		t.Fatal(err)
	}
	if f.called("/torrents/editCategory") != 1 || f.called("/torrents/createCategory") != 2 {
		t.Fatalf("create %d, edit %d", f.called("/torrents/createCategory"), f.called("/torrents/editCategory"))
	}
}

func TestMakePlanSubtractsWhatTheClientStillHolds(t *testing.T) {
	useTempCache(t)
	_, c := newFakeQbt(t)
	if err := applyPlan(c, plan{Torrents: []torrent{mk(1, 60, 2, 1)}}, settings{Dir: "/tmp/x", GB: 100}); err != nil {
		t.Fatal(err)
	}
	spent, err := spentGB(c, map[string]float64{mk(1, 60, 2, 1).Hash: 60, mk(99, 5, 2, 1).Hash: 5})
	if err != nil || spent != 60 {
		t.Fatalf("spent = %v, %v; a torrent the client no longer holds must not count", spent, err)
	}
}

func TestFirstRunHasEmptyLogArray(t *testing.T) {
	useTempCache(t)
	if lines := newLogger().recent(); lines == nil || len(lines) != 0 {
		t.Fatalf("the page expects an empty log array, got %#v", lines)
	}
}

func TestKeeperDropsWhatWillNeverArrive(t *testing.T) {
	useTempCache(t)
	f, c := newFakeQbt(t)
	old := f.now - int64((25 * time.Hour).Seconds())
	older := f.now - int64((73 * time.Hour).Seconds())
	f.categories[category] = []torrentInfo{
		{Hash: "no-info", State: "metaDL", AddedOn: old},
		{Hash: "no-move", State: "stalledDL", Progress: 0, NumSeeds: 0, AddedOn: older},
		{Hash: "fresh", State: "downloading", Progress: 0.4, AddedOn: f.now},
		{Hash: "young", State: "metaDL", AddedOn: f.now},
	}
	ledger := map[string]float64{"no-info": 1, "no-move": 1, "fresh": 1, "young": 1}
	ledger["pending:"+category+":no-info"] = 1
	if err := saveLedger(ledger); err != nil {
		t.Fatal(err)
	}
	k := newKeeper(newLogger())
	k.removeStalled(c, category)
	if got := f.hashesIn(category); fmt.Sprint(got) != "[fresh young]" {
		t.Fatalf("left in the client: %v", got)
	}
	if !f.deleted["no-move"] || f.deleted["no-info"] {
		t.Fatalf("deleteFiles flags: %v", f.deleted)
	}
	if left, _ := loadLedger(); len(left) != 2 {
		t.Fatalf("ledger holds %v", left)
	}
}

func TestKeeperKeepsDeadTorrentsInsideTheirAllowance(t *testing.T) {
	useTempCache(t)
	f, c := newFakeQbt(t)
	gb64 := int64(gib)
	f.categories[deadCategory] = []torrentInfo{
		{Hash: "rescued", State: "uploading", Size: 1 * gb64, Completed: 1 * gb64, Progress: 1, AddedOn: f.now},
		{Hash: "big", State: "downloading", Size: 30 * gb64, Completed: 15 * gb64, Progress: 0.5, AddedOn: f.now},
		{Hash: "mid", State: "stalledDL", Size: 12 * gb64, Completed: 8 * gb64, Progress: 0.66, AddedOn: f.now},
		{Hash: "small", State: "downloading", Size: 3 * gb64, Completed: 2 * gb64, Progress: 0.66, AddedOn: f.now},
		{Hash: "parked", State: "stoppedDL", Size: 5 * gb64, Completed: 4 * gb64, Progress: 0.8, AddedOn: f.now},
	}
	log := newLogger()
	k := newKeeper(log)
	// The 20 GB allowance is already exceeded, even if every download stops.
	k.enforceDead(c, settings{GB: 100})
	f.mu.Lock()
	states := map[string]string{}
	for _, x := range f.categories[deadCategory] {
		states[x.Hash] = x.State
	}
	f.mu.Unlock()
	if states["big"] != "stoppedDL" || states["mid"] != "stoppedDL" || states["small"] != "stoppedDL" {
		t.Fatalf("states: %v", states)
	}
	if states["parked"] != "stoppedDL" || states["rescued"] != "uploading" || len(f.deleted) != 0 {
		t.Fatalf("keep paused files and completed seeds: %v", states)
	}
	lines := fmt.Sprint(log.recent())
	for _, want := range []string{"救回来一个死种", "暂停了 3 个下载"} {
		if !strings.Contains(lines, want) {
			t.Fatalf("log lacks %q: %s", want, lines)
		}
	}
}

func TestDeadAllowanceIsAFifthOfTheBudgetAndAtLeastFive(t *testing.T) {
	for in, want := range map[float64]float64{100: 20, 10: 5, 7: 5, 0: 0, 2: 2, 250: 50} {
		if got := deadAllowance(settings{GB: in}); got != want {
			t.Errorf("budget %v: allowance %v, want %v", in, got, want)
		}
	}
	if deadAllowance(settings{GB: 100, DeadGB: 3}) != 3 {
		t.Error("a number the user set should win")
	}
}

func TestSharedBudget(t *testing.T) {
	useTempCache(t)
	f, c := newFakeQbt(t)
	gb := int64(gib)
	f.categories[category] = []torrentInfo{{Hash: "main", Size: 4 * gb}}
	f.categories[deadCategory] = []torrentInfo{{Hash: "parked", State: "stoppedDL", Size: 2 * gb, Completed: gb}}
	for _, answer := range []string{"yes", "no"} {
		p, err := makePlan(c, "", settings{GB: 6, DeadGB: 2, DeadChoice: answer}, 1)
		if err != nil || p.SpentGB != 6 || p.RemainingGB != 0 || len(p.Torrents) != 0 {
			t.Fatalf("paused file lost its reservation: %+v %v", p, err)
		}
	}
	f.categories[deadCategory] = []torrentInfo{{Hash: "unknown", State: "metaDL"}}
	if _, err := makePlan(c, "", settings{GB: 4}, 1); err == nil {
		t.Fatal("unknown size should block additions")
	}
}

func TestPendingRescue(t *testing.T) {
	useTempCache(t)
	_, c := newFakeQbt(t)
	x := mk(3, 2, 0, 0)
	if err := addReserved(c, deadCategory, []torrent{x}); err != nil {
		t.Fatal(err)
	}
	p, err := makePlan(c, "", settings{GB: 2}, 1)
	if err != nil || p.SpentGB != 2 || p.RemainingGB != 0 {
		t.Fatalf("missing magnet reservation: %+v %v", p, err)
	}
	pending := map[string]float64{"pending:" + deadCategory + ":" + x.Hash: 2, x.Hash: 2}
	for _, list := range [][]torrentInfo{nil, {{Hash: x.Hash}}} {
		if got, err := reservedGB(deadCategory, list, pending); err != nil || got != 2 {
			t.Fatalf("reservation counted incorrectly: %v %v", got, err)
		}
	}
}

func TestUnreadableLedgerLeavesTransfersAlone(t *testing.T) {
	useTempCache(t)
	f, c := newFakeQbt(t)
	f.categories[category] = []torrentInfo{{Hash: "active", Size: int64(gib), State: "downloading"}}
	if err := os.MkdirAll(ledgerPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	newKeeper(newLogger()).enforceDead(c, settings{GB: 10})
	if f.called("/torrents/stop") != 0 {
		t.Fatal("read failure stopped existing downloads")
	}
}

func TestRescueAdmissionBeforeMetadata(t *testing.T) {
	useTempCache(t)
	f, c := newFakeQbt(t)
	f.categories[category] = []torrentInfo{{Hash: "main", Size: 4 * int64(gib)}}
	rows := make([]string, minRows)
	for i := range rows {
		x := mk(i+1, 0.98, 0, 0)
		rows[i] = fmt.Sprintf("%s,name,0.98,0,0,%s,False", x.Hash, x.Magnet)
	}
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, sourceCSV(rows...))
	}))
	defer src.Close()
	empty, err := makePlan(c, src.URL, settings{GB: 6, Mode: "balanced"}, 1)
	if err != nil || empty.Torrents == nil || len(empty.Torrents) != 0 {
		t.Fatalf("a rescue-only list should give an empty regular preview: %+v, %v", empty, err)
	}
	s := settings{GB: 6, DeadGB: 5, DeadChoice: "yes", SourceURL: src.URL, Dir: t.TempDir()}
	k := newKeeper(newLogger())
	k.topUpDead(c, s)
	k.topUpDead(c, s)
	if got := len(f.hashesIn(deadCategory)); got != 2 {
		t.Fatalf("expected two reservations across both rounds, got %d", got)
	}
}

// The page calls these while it still holds the keeper's lock, so they must never take it.
func TestPageCallsAreSafeWhileTheKeeperLockIsHeld(t *testing.T) {
	log := newLogger()
	k := newKeeper(log)
	k.mu.Lock()
	defer k.mu.Unlock()
	done := make(chan struct{})
	go func() {
		k.nudge(true)
		_ = k.nextRun()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("nudge or nextRun waited for the keeper's own lock")
	}
	if !k.forceHeavy.Load() {
		t.Fatal("a heavy nudge must leave its mark for the next round")
	}
}
