package host

// Property tests generalising fixed bugs; see docs/property-tests.md (fix ids in brackets).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// [N17 28640fd, org.fired] Occurrences the cloud reports while the disk
// sometimes fails: every report the host acknowledged is on disk (its ledger
// entry, the schedule it took away, the Fired the engine is to hear of), so a
// retry after a refused report is taken again instead of answered from memory.
func TestProp_OrgFiredAckedOnlyOnceStored(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		h := newPropHost(t)
		defer h.Close()
		blocker := filepath.Join(h.cfg.BotDir, StateFile+".tmp")
		base := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
		n := rapid.IntRange(1, 3).Draw(t, "schedules")
		h.mu.Lock()
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("s%d", i)
			h.st.Schedules[id] = Schedule{ID: id, At: base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339Nano), Timezone: "UTC",
				Action: ScheduleAction{Kind: "notify", Text: "x"}, CreatedBy: json.RawMessage(`{"source":"engine","id":"prop"}`)}
		}
		if err := h.saveLocked(); err != nil {
			h.mu.Unlock()
			t.Fatal(err)
		}
		h.mu.Unlock()
		snapshot := func(st *state) (ledger, schedules []string, fired int) {
			for k := range st.Ledger {
				ledger = append(ledger, k)
			}
			for k := range st.Schedules {
				schedules = append(schedules, k)
			}
			sort.Strings(ledger)
			sort.Strings(schedules)
			return ledger, schedules, len(st.Fired)
		}
		for step, steps := 0, rapid.IntRange(1, 8).Draw(t, "reports"); step < steps; step++ {
			i := rapid.IntRange(0, n-1).Draw(t, "id")
			id := fmt.Sprintf("s%d", i)
			at := base.Add(time.Duration(i) * time.Minute)
			if rapid.Bool().Draw(t, "otherOccurrence") {
				at = at.Add(24 * time.Hour)
			}
			stamp := at.Format(time.RFC3339Nano)
			for attempt := 0; ; attempt++ {
				fails := attempt < 2 && rapid.IntRange(0, 2).Draw(t, "diskFails") == 0
				if fails {
					os.Mkdir(blocker, 0o700)
				}
				h.mu.Lock()
				_, seen := h.st.Ledger[occurrence(id, at)]
				h.mu.Unlock()
				_, err := h.orgFired(id, stamp, at)
				os.Remove(blocker)
				if fails && err == nil && !seen {
					t.Fatalf("report %s acknowledged although not stored", stamp)
				}
				if err != nil {
					if !fails || seen {
						t.Fatalf("report %s refused with a working disk: %v", stamp, err)
					}
					continue
				}
				break
			}
			disk, err := loadState(h.cfg.BotDir)
			if err != nil {
				t.Fatal(err)
			}
			h.mu.Lock()
			ml, ms, mf := snapshot(h.st)
			h.mu.Unlock()
			dl, ds, df := snapshot(disk)
			if fmt.Sprint(ml, ms, mf) != fmt.Sprint(dl, ds, df) {
				t.Fatalf("after %s@%s: memory %v %v %d, disk %v %v %d", id, stamp, ml, ms, mf, dl, ds, df)
			}
		}
	})
}
