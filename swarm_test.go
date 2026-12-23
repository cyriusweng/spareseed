package main

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

func mk(i int, size float64, seeders, leechers int) torrent {
	hash := fmt.Sprintf("%040x", i)
	return torrent{Hash: hash, Name: fmt.Sprintf("torrent-%d", i), SizeGB: size, Seeders: seeders,
		Leechers: leechers, Magnet: "magnet:?xt=urn:btih:" + hash}
}

const goodRow = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa,name,12.5,2,3,magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa,False"

func sourceCSV(rows ...string) string {
	return strings.Join(requiredColumns, ",") + "\n" + strings.Join(rows, "\n") + "\n"
}

func repeat(row string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = row
	}
	return out
}

func TestParseRowsDropsBrokenRowsAndKeepsGoodOnes(t *testing.T) {
	badSize := strings.Replace(goodRow, "12.5", "abc", 1)
	badMagnet := strings.Replace(goodRow, "magnet:?xt=urn:btih:", "https://example.org/", 1)
	rows := append(repeat(goodRow, minRows), repeat(badSize, 600)...)
	rows = append(rows, repeat(badMagnet, 600)...)
	torrents, dropped, err := parseRows(sourceCSV(rows...))
	if err != nil {
		t.Fatal(err)
	}
	if dropped != 1200 || len(torrents) != minRows {
		t.Fatalf("got %d kept and %d dropped, want %d and 1200", len(torrents), dropped, minRows)
	}
	if torrents[0].SizeGB != 12.5 {
		t.Fatalf("size = %v, want 12.5", torrents[0].SizeGB)
	}
}

func TestParseRowsFailsOnANewFormat(t *testing.T) {
	if _, _, err := parseRows("btih,display_name\nx,y\n"); err == nil {
		t.Fatal("a missing column must be an error")
	}
	if _, _, err := parseRows(sourceCSV(goodRow)); err == nil {
		t.Fatal("a source with far too few rows must be an error")
	}
}

func TestCandidateFollowsTheRules(t *testing.T) {
	cases := []struct {
		t    torrent
		want bool
		why  string
	}{
		{mk(1, 50, 2, 5), true, "an ordinary endangered swarm"},
		{mk(2, 50, 0, 5), false, "a dead torrent"},
		{mk(3, 50, 6, 5), false, "already healthy"},
		{mk(4, 50, 1, 11), false, "one seeder facing a crowd"},
		{mk(5, 2, 1, 11), true, "small torrents get more slack"},
		{mk(6, 50, 2, 5), false, "obsolete"},
	}
	cases[5].t.Obsolete = true
	for _, c := range cases {
		if got := isCandidate(c.t); got != c.want {
			t.Errorf("%s: isCandidate = %v, want %v", c.why, got, c.want)
		}
	}
}

func samplePool() []torrent {
	pool := []torrent{}
	for i := 1; i < 400; i++ {
		pool = append(pool, mk(i, float64(i)/10, 2, 1))
	}
	pool = append(pool, mk(900, 30, 0, 0), mk(901, 30, 2, 40))
	return pool
}

func TestChooseHonoursBudgetAndRulesInEveryMode(t *testing.T) {
	for _, mode := range modes {
		chosen, used, err := choose(samplePool(), 50, mode, 1, nil)
		if err != nil {
			t.Fatal(err)
		}
		sum := 0.0
		seen := map[string]bool{}
		for _, x := range chosen {
			sum += x.SizeGB
			if seen[x.Hash] {
				t.Fatalf("%s: %s chosen twice", mode, x.Hash)
			}
			seen[x.Hash] = true
			if x.Hash == mk(900, 30, 0, 0).Hash || x.Hash == mk(901, 30, 2, 40).Hash {
				t.Fatalf("%s: picked a torrent the rules forbid: %s", mode, x.Name)
			}
		}
		if used > 50 || math.Abs(sum-used) > 1e-9 {
			t.Fatalf("%s: used %v, sum %v, budget 50", mode, used, sum)
		}
	}
}

func TestSmallCoversMoreTorrentsThanBig(t *testing.T) {
	small, _, _ := choose(samplePool(), 50, "small", 1, nil)
	big, usedBig, _ := choose(samplePool(), 50, "big", 1, nil)
	if len(small) <= len(big) || usedBig == 0 {
		t.Fatalf("small %d vs big %d (%.1f GB)", len(small), len(big), usedBig)
	}
	if maxOf(big) <= maxOf(small) {
		t.Fatal("big mode should start with a larger torrent than small mode")
	}
}

func maxOf(list []torrent) float64 {
	m := 0.0
	for _, x := range list {
		if x.SizeGB > m {
			m = x.SizeGB
		}
	}
	return m
}

func TestChooseIsStablePerSeedAndDiffersAcrossSeeds(t *testing.T) {
	first, _, _ := choose(samplePool(), 50, "small", 7, nil)
	again, _, _ := choose(samplePool(), 50, "small", 7, nil)
	other, _, _ := choose(samplePool(), 50, "small", 8, nil)
	if hashes(first) != hashes(again) {
		t.Fatal("the same seed must give the same plan")
	}
	if hashes(first) == hashes(other) {
		t.Fatal("another seed should give another plan")
	}
}

func hashes(list []torrent) string {
	out := []string{}
	for _, x := range list {
		out = append(out, x.Hash)
	}
	return strings.Join(out, ",")
}

func TestChooseExcludesAndRejectsABadMode(t *testing.T) {
	chosen, _, _ := choose(samplePool(), 50, "small", 1, nil)
	exclude := map[string]bool{}
	for _, x := range chosen {
		exclude[x.Hash] = true
	}
	next, _, _ := choose(samplePool(), 50, "small", 1, exclude)
	for _, x := range next {
		if exclude[x.Hash] {
			t.Fatal("an excluded torrent came back")
		}
	}
	if _, _, err := choose(samplePool(), 50, "sideways", 1, nil); err == nil {
		t.Fatal("an unknown mode must be an error")
	}
}

func TestChooseDeadHoldsOnlyDeadTorrents(t *testing.T) {
	pool := append(samplePool(), mk(910, 3, 0, 0), mk(911, 7, 0, 0), mk(912, 1, 0, 0))
	obsolete := mk(913, 2, 0, 0)
	obsolete.Obsolete = true
	pool = append(pool, obsolete)
	chosen := chooseDead(pool, 2, 3, nil)
	if len(chosen) != 2 {
		t.Fatalf("got %d, want 2", len(chosen))
	}
	for _, x := range chosen {
		if x.Seeders != 0 || x.Obsolete {
			t.Fatalf("picked a torrent that is not dead: %+v", x)
		}
	}
	if chosen[0].SizeGB != 1 {
		t.Fatalf("the smallest dead torrent should come first, got %v", chosen[0].SizeGB)
	}
	exclude := map[string]bool{chosen[0].Hash: true}
	again := chooseDead(pool, 2, 3, exclude)
	if again[0].Hash == chosen[0].Hash || len(again) != 2 {
		t.Fatal("exclude was ignored")
	}
	if chooseDead(pool, 0, 3, nil) != nil {
		t.Fatal("a count of 0 should give nothing")
	}
}
