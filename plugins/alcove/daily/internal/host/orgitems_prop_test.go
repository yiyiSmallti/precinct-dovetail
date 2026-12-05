package host

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// [N11 d2352e1] org.clear scrubs every org item shown here but cloister's
// own wipe notices, including items older than keep and items an earlier,
// failed org.clear already scrubbed (their view may still show the old
// content): the org.clear that finally succeeds reposts all of them.
func TestProp_OrgClearRepostsEveryItem(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var mu sync.Mutex
		var posted []string
		failAt := -1
		post := func(_ context.Context, it Item) error {
			mu.Lock()
			defer mu.Unlock()
			if failAt == 0 {
				failAt = -1
				return errors.New("view unavailable")
			}
			if failAt > 0 {
				failAt--
			}
			posted = append(posted, strings.TrimPrefix(it.ID, orgItemPrefix))
			return nil
		}
		h := newPropHostPost(t, post)
		defer h.Close()
		now := time.Now()
		var want []string
		items := map[string]*orgItem{}
		for i, n := 0, rapid.IntRange(1, 6).Draw(t, "items"); i < n; i++ {
			wipe := rapid.IntRange(0, 3).Draw(t, "wipeNotice") == 0
			old := rapid.Bool().Draw(t, "old")
			id := fmt.Sprintf("it%d", i)
			if wipe {
				id = "wipe-" + id
			} else {
				want = append(want, id)
			}
			o := &orgItem{Title: "t", Text: "secret " + id, At: now.Add(-time.Hour)}
			if old {
				o.At = now.Add(-2 * keep)
			}
			if rapid.Bool().Draw(t, "buttons") {
				o.Actions = []Button{{Label: "好"}}
			}
			items[id] = o
		}
		h.mu.Lock()
		h.st.OrgItems = items
		// Stored long ago: a save prunes what it may.
		h.saveLocked()
		h.mu.Unlock()
		sort.Strings(want)

		// Some tries fail part-way through the reposts; the last succeeds.
		for tries := rapid.IntRange(0, 3).Draw(t, "failedTries"); ; tries-- {
			fa := -1
			if tries > 0 {
				fa = rapid.IntRange(0, len(want)).Draw(t, "failAfter")
			}
			mu.Lock()
			posted, failAt = nil, fa
			mu.Unlock()
			_, err := h.orgClear(context.Background(), []byte(`{"keep_prefix":"wipe-"}`))
			if tries <= 0 {
				if err != nil {
					t.Fatalf("org.clear: %v", err)
				}
				break
			}
		}
		mu.Lock()
		got := append([]string(nil), posted...)
		mu.Unlock()
		sort.Strings(got)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("last org.clear reposted %v, want %v", got, want)
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, id := range want {
			if o := h.st.OrgItems[id]; o == nil || o.Text != orgCleared || len(o.Actions) != 0 || o.Title != "" {
				t.Fatalf("%s not scrubbed: %+v", id, o)
			}
		}
	})
}

// [N07 c31eaef] Importing a skill copies its files owner-only but keeps the
// owner's execute bit, so a helper script stays runnable.
func TestProp_CopyTreeKeepsExecBit(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		src, err := os.MkdirTemp("", "skillsrc")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(src)
		dst := src + "-copy"
		defer os.RemoveAll(dst)
		want := map[string]fs.FileMode{}
		for i, n := 0, rapid.IntRange(1, 6).Draw(t, "files"); i < n; i++ {
			rel := rapid.SampledFrom([]string{"SKILL.md", "run.sh", "scripts/a.py", "scripts/b", "ref/x.md", "ref/deep/y"}).Draw(t, "path")
			perm := fs.FileMode(rapid.SampledFrom([]int{0o600, 0o644, 0o700, 0o755, 0o711, 0o640, 0o500, 0o400}).Draw(t, "perm"))
			p := filepath.Join(src, rel)
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.Remove(p)
			if err := os.WriteFile(p, []byte(rel), 0o600); err != nil {
				t.Fatal(err)
			}
			os.Chmod(p, perm)
			want[rel] = 0o600 | perm&0o100
		}
		if err := copyTree(src, dst); err != nil {
			t.Fatal(err)
		}
		for rel, w := range want {
			st, err := os.Stat(filepath.Join(dst, rel))
			if err != nil {
				t.Fatal(err)
			}
			if st.Mode().Perm() != w {
				t.Fatalf("%s copied with %v, want %v", rel, st.Mode().Perm(), w)
			}
		}
	})
}
