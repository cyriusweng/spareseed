package main

// The keeper is the part that runs by itself. It re-reads the swarm list when the source has
// changed, swaps out torrents that will never arrive, tops the budget back up, and keeps the dead
// torrents inside their own allowance. The user never has to think about it.

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const (
	lightInterval = 5 * time.Minute // checks that need only the client
	heavyInterval = 2 * time.Hour   // the source data refreshes every 2 hours
	metaStall     = 24 * time.Hour  // no metadata for this long means nobody reachable has the file
	progressStall = 72 * time.Hour  // metadata arrived, yet almost nothing moved and no seeder is connected
	minProgress   = 0.01
	deadSpeed     = 1 << 20 // bytes per second per dead torrent, to bound what lands between two checks
)

type keeper struct {
	// mu makes the keeper and the page one writer at a time for the client and the ledger.
	mu         sync.Mutex
	forceHeavy atomic.Bool  // set by nudge; read and cleared by the next tick
	nextUnix   atomic.Int64 // when the next round is due, in Unix seconds
	log        *logger
	wake       chan struct{}
	lastHeavy  time.Time
	done       map[string]bool // dead torrents already reported as rescued
}

func newKeeper(log *logger) *keeper {
	return &keeper{log: log, wake: make(chan struct{}, 1), done: map[string]bool{}}
}

// run loops until the process ends. A nudge starts a round at once.
func (k *keeper) run() {
	k.tick()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if time.Now().Unix() >= k.nextUnix.Load() {
				k.tick()
			}
		case <-k.wake:
			k.tick()
		}
	}
}

// nudge starts a round soon. heavy makes that round re-read the source list.
// It never takes the keeper's lock: the page calls it while it still holds that lock.
func (k *keeper) nudge(heavy bool) {
	if heavy {
		k.forceHeavy.Store(true)
	}
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

// nextRun reports when the next round is due. Safe to call with or without the keeper's lock.
func (k *keeper) nextRun() time.Time {
	return time.Unix(k.nextUnix.Load(), 0)
}

func (k *keeper) tick() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.nextUnix.Store(time.Now().Add(lightInterval).Unix())
	s, err := loadSettings()
	if err != nil {
		k.log.add("读不了设置文件：%v", err)
		return
	}
	if !s.Enabled {
		return
	}
	c := newClient(clientURL(s))
	if _, err := c.version(); err != nil {
		// qBittorrent is closed. That is normal after a reboot or at night; try again next round.
		return
	}
	k.light(c, s)
	if k.forceHeavy.Swap(false) || time.Since(k.lastHeavy) >= heavyInterval {
		k.heavy(c, s)
		k.lastHeavy = time.Now()
	}
}

// light holds the checks that need only the client.
func (k *keeper) light(c *client, s settings) {
	if !s.KeepStalled {
		k.removeStalled(c, category)
	}
	if s.DeadChoice == "yes" {
		k.removeStalled(c, deadCategory)
		k.enforceDead(c, s)
	}
}

// heavy re-reads the swarm list and fills whatever is left of the budget.
func (k *keeper) heavy(c *client, s settings) {
	p, err := makePlan(c, sourceURL(s), s, 0)
	if err != nil {
		k.log.add("这次拿不到清单，先跳过：%v", err)
	} else if len(p.Torrents) > 0 {
		if err := applyPlan(c, p, s); err != nil {
			k.log.add("补充种子没成功：%v", err)
		} else {
			k.log.add("按最新清单补充了 %d 个种子，共 %.2f GB", len(p.Torrents), p.UsedGB)
		}
	}
	if s.DeadChoice == "yes" {
		k.topUpDead(c, s)
	}
}

// removeStalled drops torrents that will never come, so their budget goes to others.
func (k *keeper) removeStalled(c *client, cat string) {
	list, err := c.torrentsIn(cat)
	if err != nil {
		return
	}
	ledger, err := loadLedger()
	if err != nil {
		return
	}
	now := time.Now().Unix()
	var noInfo, noMove []string
	for _, t := range list {
		age := now - t.AddedOn
		switch {
		case t.State == "metaDL" && age >= int64(metaStall.Seconds()):
			noInfo = append(noInfo, t.Hash)
		case t.State == "stalledDL" && t.Progress < minProgress && t.NumSeeds == 0 && age >= int64(progressStall.Seconds()):
			noMove = append(noMove, t.Hash)
		}
	}
	if len(noInfo) == 0 && len(noMove) == 0 {
		return
	}
	if len(noInfo) > 0 {
		if err := c.delete(noInfo, false); err != nil {
			k.log.add("想移除拿不到信息的种子，没成功：%v", err)
			return
		}
		k.log.add("%d 个种子过了一天还拿不到信息，已经移除，预算让给别的种子", len(noInfo))
	}
	if len(noMove) > 0 {
		if err := c.delete(noMove, true); err != nil {
			k.log.add("想换掉没动静的种子，没成功：%v", err)
			return
		}
		k.log.add("%d 个种子三天几乎没动、也没人在做种，已经删掉换别的", len(noMove))
	}
	for _, hash := range append(noInfo, noMove...) {
		delete(ledger, hash)
	}
	if err := saveLedger(ledger); err != nil {
		k.log.add("账本没存上：%v", err)
	}
}

// enforceDead keeps the dead torrents inside their own allowance. Each starts as a magnet that
// costs nothing, yet many find a partial copy somewhere and begin to take disk space. The largest
// active ones are stopped once the allowance is used up, and started again when there is room for
// them to finish. A dead torrent that completes is the whole point: one more copy saved.
func (k *keeper) enforceDead(c *client, s settings) {
	list, err := c.torrentsIn(deadCategory)
	if err != nil {
		return
	}
	allowance := int64(deadAllowance(s) * gib)
	var active, parked []torrentInfo
	var usedActive, usedParked int64
	for _, t := range list {
		if t.Progress >= 1 && !k.done[t.Hash] {
			k.done[t.Hash] = true
			k.log.add("救回来一个死种：%s（%.2f GB）", t.Name, float64(t.Size)/gib)
		}
		if t.stopped() {
			parked = append(parked, t)
			usedParked += t.Completed
			continue
		}
		active = append(active, t)
		usedActive += t.Completed
	}
	sort.Slice(active, func(i, j int) bool { return active[i].Completed > active[j].Completed })
	var stop []string
	for i := 0; usedActive > allowance && i < len(active); i++ {
		stop = append(stop, active[i].Hash)
		usedActive -= active[i].Completed
	}
	if len(stop) > 0 && c.setStopped(stop, true) == nil {
		k.log.add("死种占的空间超过了 %.0f GB，先暂停了 %d 个", float64(allowance)/gib, len(stop))
	}
	room := allowance - usedActive - usedParked
	remaining := func(t torrentInfo) int64 { return max(t.Size-t.Completed, 0) }
	sort.Slice(parked, func(i, j int) bool { return remaining(parked[i]) < remaining(parked[j]) })
	var start []string
	for _, t := range parked {
		if need := remaining(t); need <= room {
			start = append(start, t.Hash)
			room -= need
		}
	}
	if len(start) > 0 && c.setStopped(start, false) == nil {
		k.log.add("死种那边有空余了，恢复了 %d 个", len(start))
	}
}

// topUpDead holds up to deadCap torrents that have no seeder. They start as magnets and cost no
// disk space until one of them finds data.
func (k *keeper) topUpDead(c *client, s settings) {
	heldList, err := c.torrentsIn(deadCategory)
	if err != nil || len(heldList) >= deadCap {
		return
	}
	torrents, _, err := load(sourceURL(s), false)
	if err != nil {
		k.log.add("拿不到清单，死种这次先不补：%v", err)
		return
	}
	exclude := map[string]bool{}
	for _, t := range heldList {
		exclude[t.Hash] = true
	}
	if main, err := c.torrentsIn(category); err == nil {
		for _, t := range main {
			exclude[t.Hash] = true
		}
	}
	if ledger, err := loadLedger(); err == nil {
		for hash := range ledger {
			exclude[hash] = true
		}
	}
	seed, err := installSeed()
	if err != nil {
		return
	}
	chosen := chooseDead(torrents, deadCap-len(heldList), seed, exclude)
	if len(chosen) == 0 {
		return
	}
	magnets := make([]string, 0, len(chosen))
	for _, t := range chosen {
		magnets = append(magnets, t.Magnet)
	}
	if err := c.ensureCategory(deadCategory, s.Dir); err != nil {
		return
	}
	if err := c.add(magnets, deadCategory, deadSpeed); err != nil {
		k.log.add("想挂死种，没成功：%v", err)
		return
	}
	k.log.add("又挂了 %d 个没人做种的种子碰运气", len(chosen))
}
