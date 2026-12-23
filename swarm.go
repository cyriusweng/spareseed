package main

// Swarm health data: download a CSV, validate each row, and choose torrents for a disk budget.
//
// The default source is the public-domain swarm_triage.csv of the ATor project
// (https://github.com/Project-ELYX/ATor, data branch, refreshed every 2 hours).
// Any CSV with the same columns can serve as a source.

import (
	"encoding/csv"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	defaultSourceURL = "https://raw.githubusercontent.com/Project-ELYX/ATor/data/swarm_triage.csv"
	minRows          = 1000 // the default file holds about 25,000 rows, so far fewer means the source broke

	// Selection rules: take swarms with 1 to 5 seeders and leave dead ones for later.
	minSeeders, maxSeeders = 1, 5
	// Skip a lone seeder facing a crowd: nobody there is serving the full file.
	maxLeechers      = 10
	maxLeechersSmall = 20 // small torrents naturally show more leechers
	smallTorrentGB   = 10.0

	bigShare = 0.25 // in balanced mode this share of the budget goes to the largest torrents
	bigMinGB = 5.0  // below this the big share stays unused instead of being filled with small torrents
)

var modes = []string{"balanced", "small", "big"}

var requiredColumns = []string{"btih", "display_name", "data_size_gb", "live_seeders", "live_leechers",
	"magnet_link", "obsolete"}

type torrent struct {
	Hash     string  `json:"hash"`
	Name     string  `json:"name"`
	SizeGB   float64 `json:"size_gb"`
	Seeders  int     `json:"seeders"`
	Leechers int     `json:"leechers"`
	Magnet   string  `json:"magnet"`
	Obsolete bool    `json:"obsolete"`
}

func sourceCachePath(source string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(source))
	return filepath.Join(cacheDir(), fmt.Sprintf("source-%08x.csv", h.Sum32()))
}

// loadText returns the CSV text, reusing the cached copy while the source is unchanged.
func loadText(source string, refresh bool) (string, error) {
	path := sourceCachePath(source)
	req, err := http.NewRequest(http.MethodGet, source, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "spareseed/0.2")
	if !refresh {
		if etag, err := os.ReadFile(path + ".etag"); err == nil {
			req.Header.Set("If-None-Match", strings.TrimSpace(string(etag)))
		}
	}
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return cachedText(path, source, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return cachedText(path, source, nil)
	}
	if resp.StatusCode != http.StatusOK {
		return cachedText(path, source, fmt.Errorf("%s returned HTTP %d", source, resp.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return cachedText(path, source, err)
	}
	if err := os.MkdirAll(cacheDir(), 0o700); err != nil {
		return "", err
	}
	if err := writeAtomic(path, body, 0o600); err != nil {
		return "", err
	}
	if err := os.WriteFile(path+".etag", []byte(resp.Header.Get("ETag")), 0o600); err != nil {
		return "", err
	}
	return string(body), nil
}

// cachedText returns the cached copy. The data moves over hours, so an older copy still chooses
// well: say so and carry on. Without a copy, the fetch error is returned.
func cachedText(path, source string, fetchErr error) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if fetchErr != nil {
			return "", fmt.Errorf("拿不到清单，也没有可用的缓存：%w", fetchErr)
		}
		return "", fmt.Errorf("清单没有更新，也找不到缓存的那份（%s）", path)
	}
	if fetchErr != nil {
		fmt.Fprintf(os.Stderr, "warning: could not fetch %s (%v); using the cached copy\n", source, fetchErr)
	}
	return string(data), nil
}

// parseRows validates rows where the data enters: keeps typed rows, counts the broken ones,
// and fails on a new format.
func parseRows(text string) ([]torrent, int, error) {
	reader := csv.NewReader(strings.NewReader(text))
	reader.FieldsPerRecord = -1 // each row is judged against the header by index
	reader.LazyQuotes = true
	header, err := reader.Read()
	if err != nil {
		return nil, 0, fmt.Errorf("cannot read the header of the source CSV: %w", err)
	}
	index := map[string]int{}
	for i, name := range header {
		index[strings.TrimSpace(name)] = i
	}
	var missing []string
	for _, name := range requiredColumns {
		if _, ok := index[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, 0, fmt.Errorf("the source CSV lacks the columns %v, so its format changed", missing)
	}
	var torrents []torrent
	dropped := 0
	for {
		row, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			dropped++
			continue
		}
		if t, ok := parseRow(row, index); ok {
			torrents = append(torrents, t)
		} else {
			dropped++
		}
	}
	if len(torrents) < minRows {
		return nil, 0, fmt.Errorf("only %d usable rows in the source CSV, expected about 25,000", len(torrents))
	}
	return torrents, dropped, nil
}

// parseRow returns one typed torrent, or false when the row is broken.
func parseRow(row []string, index map[string]int) (torrent, bool) {
	get := func(name string) string {
		if i := index[name]; i < len(row) {
			return strings.TrimSpace(row[i])
		}
		return ""
	}
	size, errSize := strconv.ParseFloat(get("data_size_gb"), 64)
	seeders, errSeeders := strconv.Atoi(get("live_seeders"))
	leechers, errLeechers := strconv.Atoi(get("live_leechers"))
	if errSize != nil || errSeeders != nil || errLeechers != nil {
		return torrent{}, false
	}
	t := torrent{
		Hash:     strings.ToLower(get("btih")),
		Name:     get("display_name"),
		SizeGB:   size,
		Seeders:  seeders,
		Leechers: leechers,
		Magnet:   get("magnet_link"),
		Obsolete: strings.EqualFold(get("obsolete"), "true"),
	}
	usable := len(t.Hash) == 40 && isLowerHex(t.Hash) && !math.IsNaN(size) && !math.IsInf(size, 0) &&
		strings.HasPrefix(t.Magnet, "magnet:?xt=urn:btih:")
	return t, usable
}

func isLowerHex(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// load returns (torrents, dropped_count) from the source URL.
func load(source string, refresh bool) ([]torrent, int, error) {
	text, err := loadText(source, refresh)
	if err != nil {
		return nil, 0, err
	}
	return parseRows(text)
}

// isCandidate applies the selection rules to one torrent.
func isCandidate(t torrent) bool {
	if t.Obsolete || t.Seeders < minSeeders || t.Seeders > maxSeeders {
		return false
	}
	cap := maxLeechers
	if t.SizeGB <= smallTorrentGB {
		cap = maxLeechersSmall
	}
	return t.Leechers <= cap
}

type stratum struct{ seeders, band int }

// groupStrata groups by seeder count and size band, shuffled inside each group.
func groupStrata(pool []torrent, rng *rand.Rand) map[stratum][]torrent {
	groups := map[stratum][]torrent{}
	for _, t := range pool {
		band := -1
		if t.SizeGB >= 1 {
			band = int(math.Log2(t.SizeGB))
		}
		key := stratum{t.Seeders, band}
		groups[key] = append(groups[key], t)
	}
	// Walk the groups in a fixed order: a map's order is random, and the draws must be repeatable.
	for _, key := range sortedStrata(groups, false) {
		m := groups[key]
		rng.Shuffle(len(m), func(i, j int) { m[i], m[j] = m[j], m[i] })
	}
	return groups
}

func sortedStrata(groups map[stratum][]torrent, bandDesc bool) []stratum {
	keys := make([]stratum, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].seeders != keys[j].seeders {
			return keys[i].seeders < keys[j].seeders
		}
		if bandDesc {
			return keys[i].band > keys[j].band
		}
		return keys[i].band < keys[j].band
	})
	return keys
}

// smallOrder puts the fewest seeders first, then the smallest band first.
func smallOrder(groups map[stratum][]torrent) []torrent {
	var order []torrent
	for _, k := range sortedStrata(groups, false) {
		order = append(order, groups[k]...)
	}
	return order
}

// fill takes torrents in the given order while they fit.
func fill(order []torrent, budget float64) ([]torrent, float64) {
	var chosen []torrent
	used := 0.0
	for _, t := range order {
		if used+t.SizeGB <= budget {
			chosen = append(chosen, t)
			used += t.SizeGB
		}
	}
	return chosen, used
}

// bigFirst takes the largest torrents that fit, fewest seeders first, and stops before filling
// with small ones.
func bigFirst(groups map[stratum][]torrent, budget float64) ([]torrent, float64) {
	var chosen []torrent
	used := 0.0
	for _, k := range sortedStrata(groups, true) {
		members := slices.Clone(groups[k])
		sort.SliceStable(members, func(i, j int) bool { return members[i].SizeGB > members[j].SizeGB })
		for _, t := range members {
			if budget-used < bigMinGB {
				return chosen, used
			}
			if used+t.SizeGB <= budget {
				chosen = append(chosen, t)
				used += t.SizeGB
			}
		}
	}
	return chosen, used
}

// choose picks torrents that fit the budget. A pure function: same inputs give the same list.
//
// small: as many torrents as fit. big: the largest ones first.
// balanced: bigShare of the budget goes to big torrents and the rest to small ones.
func choose(torrents []torrent, budget float64, mode string, seed int64, exclude map[string]bool) ([]torrent, float64, error) {
	if !slices.Contains(modes, mode) {
		return nil, 0, fmt.Errorf("mode must be one of %v, got %q", modes, mode)
	}
	rng := rand.New(rand.NewPCG(uint64(seed), uint64(seed)))
	var pool []torrent
	for _, t := range torrents {
		if !exclude[t.Hash] && t.SizeGB > 0 && t.SizeGB <= budget && isCandidate(t) {
			pool = append(pool, t)
		}
	}
	groups := groupStrata(pool, rng)
	if mode == "small" {
		chosen, used := fill(smallOrder(groups), budget)
		return chosen, used, nil
	}
	if mode == "big" {
		chosen, used := bigFirst(groups, budget)
		return chosen, used, nil
	}
	big, usedBig := bigFirst(groups, budget*bigShare)
	taken := map[string]bool{}
	for _, t := range big {
		taken[t.Hash] = true
	}
	var restPool []torrent
	for _, t := range pool {
		if !taken[t.Hash] {
			restPool = append(restPool, t)
		}
	}
	small, usedSmall := fill(smallOrder(groupStrata(restPool, rng)), budget-usedBig)
	return append(big, small...), usedBig + usedSmall, nil
}
