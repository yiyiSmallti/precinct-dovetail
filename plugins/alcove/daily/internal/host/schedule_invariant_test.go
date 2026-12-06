package host

// 不变量 DY-1/DY-2（日程到点，engine.go step/setLocked/fireLocked）：
//  DY-1 同一日程的同一次发生（id + 时刻，按 UTC 归一）至多触发一次，即使
//       引擎在收到 schedule.fired 之前用 schedule.sync 再次下发它（包括用
//       不同时区写法表示同一时刻）；
//  DY-2 step(now) 之后，副本里不再有 At <= now 的日程（到点必弹出，个人宿主
//       始终 firing）；每个同步过、到期且未被取消的发生恰好触发一次。
// 随机模型：假时钟，随机 schedule.sync / 重发 / 推进时间 / step。

import (
	"context"
	"fmt"
	"math/rand"
	"net"
	"sync"
	"testing"
	"time"
)

func TestInvariantScheduleFiresOncePerOccurrence(t *testing.T) {
	for seed := int64(1); seed <= 30; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { scheduleRun(t, seed) })
	}
}

func scheduleRun(t *testing.T, seed int64) {
	rng := rand.New(rand.NewSource(seed))
	base := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	var clock sync.Mutex // Now is read by goroutines step starts (postNotices → save)
	now := base
	nowFn := func() time.Time { clock.Lock(); defer clock.Unlock(); return now }
	dir := t.TempDir()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	h, err := New(Config{BotDir: dir, Listener: ln, Endpoint: ln.Addr().String(), Now: nowFn,
		Launch: func(context.Context, map[string]string) error { return fmt.Errorf("no engine") },
		Post:   func(context.Context, Item) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		// postNotices and launch attempts run in goroutines step started: let them finish before the folder goes.
		for i := 0; i < 200; i++ {
			h.mu.Lock()
			busy := h.posting
			h.mu.Unlock()
			if !busy {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		h.Close()
		time.Sleep(20 * time.Millisecond)
	}()
	zones := []*time.Location{time.UTC, time.FixedZone("CST", 8*3600), time.FixedZone("X", -5*3600)}
	synced := map[string]time.Time{} // occurrence key → instant, for every schedule ever synced
	for step := 0; step < 120; step++ {
		switch r := rng.Intn(10); {
		case r < 4: // schedule.sync of a new or changed schedule
			id := fmt.Sprintf("s%d", rng.Intn(6))
			at := base.Add(time.Duration(rng.Intn(200)) * time.Second)
			kind := []string{"notify", "trigger"}[rng.Intn(2)]
			h.mu.Lock()
			sc := Schedule{ID: id, At: at.In(zones[rng.Intn(3)]).Format(time.RFC3339Nano), Timezone: "UTC", Action: ScheduleAction{Kind: kind, Text: "x"}}
			h.setLocked(sc)
			if _, kept := h.st.Schedules[id]; kept {
				synced[occurrence(id, at)] = at
			}
			h.mu.Unlock()
		case r < 6: // the engine resends something it already synced (it has not heard schedule.fired)
			h.mu.Lock()
			for k, at := range synced {
				id := k[:len("s0")]
				h.setLocked(Schedule{ID: id, At: at.In(zones[rng.Intn(3)]).Format(time.RFC3339Nano), Timezone: "UTC", Action: ScheduleAction{Kind: "notify", Text: "x"}})
				break
			}
			h.mu.Unlock()
		default:
			clock.Lock()
			now = now.Add(time.Duration(rng.Intn(40)) * time.Second)
			clock.Unlock()
			h.step()
			h.mu.Lock()
			for id, sc := range h.st.Schedules {
				at, _ := time.Parse(time.RFC3339Nano, sc.At)
				if !at.After(nowFn()) {
					t.Fatalf("DY-2: after step(%s) schedule %s (%s) is due but not fired", nowFn(), id, sc.At)
				}
			}
			h.mu.Unlock()
		}
		h.mu.Lock()
		count := map[string]int{}
		for _, f := range h.st.Fired {
			at, _ := time.Parse(time.RFC3339Nano, f.At)
			k := occurrence(f.ID, at)
			if count[k]++; count[k] > 1 {
				t.Fatalf("DY-1: occurrence %s fired %d times", k, count[k])
			}
		}
		h.mu.Unlock()
	}
}
