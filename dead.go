package main

// Choosing dead torrents: the ones with no seeder at all. Held in the client they cost no disk
// space until someone with the full file shows up.

import (
	"math"
	"math/rand/v2"
	"sort"
)

// chooseDead picks up to count torrents that have no seeder. Smaller ones go first, shuffled
// inside each size band so volunteers spread out over the list.
func chooseDead(torrents []torrent, count int, seed int64, exclude map[string]bool) []torrent {
	if count <= 0 {
		return nil
	}
	rng := rand.New(rand.NewPCG(uint64(seed), uint64(seed)))
	bands := map[int][]torrent{}
	for _, t := range torrents {
		if t.Obsolete || t.Seeders != 0 || t.SizeGB <= 0 || exclude[t.Hash] {
			continue
		}
		band := int(math.Log2(t.SizeGB))
		if t.SizeGB < 1 {
			band = -1
		}
		bands[band] = append(bands[band], t)
	}
	order := make([]int, 0, len(bands))
	for band := range bands {
		order = append(order, band)
	}
	sort.Ints(order)
	var chosen []torrent
	for _, band := range order {
		members := bands[band]
		rng.Shuffle(len(members), func(i, j int) { members[i], members[j] = members[j], members[i] })
		for _, t := range members {
			if len(chosen) == count {
				return chosen
			}
			chosen = append(chosen, t)
		}
	}
	return chosen
}
