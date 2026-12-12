package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Masterminds/semver/v3"

	"github.com/yiyiSmallti/precinct-dovetail/registry/index"
	"github.com/yiyiSmallti/precinct-dovetail/registry/pkgfile"
	"github.com/yiyiSmallti/precinct-dovetail/registry/signing"
	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// maxPackage bounds a download; the index states each package's size.
const maxPackage = 512 << 20

// market is the state behind the settings page: the index in use, what is
// installed, and the installs in progress.
type market struct {
	h     *alcove.Host
	hello alcove.Hello

	mu        sync.Mutex
	loc       string // index location: a URL or a local folder
	src       *index.Source
	ix        *index.Index // verified; nil until a refresh succeeds
	keys      []signing.PublicKey
	loaded    time.Time
	loading   bool
	gen       int               // counts refreshes: only the latest one's result is kept
	err       string            // why the last refresh failed
	installed map[string]string // name → version
	jobs      map[string]string // name → what its install is doing
	notes     map[string]string // name → how its last install ended
}

func newMarket(h *alcove.Host, hello alcove.Hello) *market {
	return &market{h: h, hello: hello, loading: true, installed: map[string]string{}, jobs: map[string]string{}, notes: map[string]string{}}
}

// stored is the plugin's settings namespace.
type stored struct {
	Index string `json:"index"`
}

// refreshEvery is how often the market reads the index again on its own, so
// a version published while Alcove runs shows up (「插件市场 · N 个更新」)
// without a restart or a click on 刷新.
var refreshEvery = 2 * time.Hour

// watch refreshes every interval until ctx ends.
func (m *market) watch(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.refresh(ctx)
		}
	}
}

// refresh reads the index location from settings, loads and verifies the
// index against Alcove's trusted keys, and reads what is installed.
func (m *market) refresh(ctx context.Context) {
	m.mu.Lock()
	m.loading = true
	m.gen++
	gen := m.gen
	m.mu.Unlock()
	m.render()

	loc, src, ix, keys, installed, err := m.load(ctx)
	m.mu.Lock()
	if gen != m.gen {
		// A later refresh (the user saved another address) is under way or
		// done: this one's source is no longer the selected one.
		m.mu.Unlock()
		return
	}
	m.loading = false
	switch {
	case err == nil:
		m.loc, m.err, m.src, m.ix, m.keys, m.loaded = loc, "", src, ix, keys, time.Now()
	case loc != "" && loc != m.loc:
		// A new address failed: the rows still listed came from the old one,
		// and installing them would download from there.
		m.loc, m.err, m.src, m.ix, m.keys = loc, err.Error(), nil, nil, nil
	default:
		m.err = err.Error()
	}
	if installed != nil {
		m.installed = installed
	}
	m.mu.Unlock()
	m.render()
}

func (m *market) load(ctx context.Context) (loc string, src *index.Source, ix *index.Index, keys []signing.PublicKey, installed map[string]string, err error) {
	installed, err = m.listInstalled(ctx)
	if err != nil {
		return "", nil, nil, nil, nil, err
	}
	var st stored
	if raw, err := m.h.SettingsRead(ctx, Name); err == nil && len(raw) > 0 {
		json.Unmarshal(raw, &st)
	}
	loc = strings.TrimSpace(st.Index)
	if loc == "" {
		loc = defaultIndex
	}
	if loc == "" {
		return "", nil, nil, nil, installed, nil
	}
	raw, err := m.h.TrustedKeys(ctx)
	if err != nil {
		return loc, nil, nil, nil, installed, err
	}
	for _, k := range raw {
		if pk, err := signing.ParsePublic(k); err == nil {
			keys = append(keys, pk)
		}
	}
	if src, err = index.Open(loc); err != nil {
		return loc, nil, nil, nil, installed, err
	}
	if ix, err = src.Load(); err != nil {
		return loc, nil, nil, nil, installed, err
	}
	if _, err := ix.Verify(keys); err != nil {
		// A newer index than this sidecar knows: the user has to update the
		// plugin, so say that instead of exposing the schema number alone.
		var tooNew *index.SchemaTooNewError
		if errors.As(err, &tooNew) {
			return loc, nil, nil, nil, installed, fmt.Errorf("市场插件版本太旧，请更新 Alcove（Dovetail 随 Alcove 一起更新；索引 schemaVersion %d，本插件最多支持 %d）", tooNew.Got, tooNew.Max)
		}
		return loc, nil, nil, nil, installed, fmt.Errorf("索引签名不可信：%w", err)
	}
	return loc, src, ix, keys, installed, nil
}

func (m *market) listInstalled(ctx context.Context) (map[string]string, error) {
	ps, err := m.h.PluginsList(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, p := range ps {
		if !p.Incomplete {
			out[p.Name] = p.Version
		}
	}
	return out, nil
}

// action handles the page's buttons. Long work runs in the background:
// Alcove waits only briefly for onUiAction.
func (m *market) action(action string, payload json.RawMessage) error {
	switch {
	case action == "submit" || action == "refresh":
		var q struct {
			Values struct {
				Index *string `json:"index"`
			} `json:"values"`
		}
		json.Unmarshal(payload, &q)
		if v := q.Values.Index; v != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := m.h.SettingsWrite(ctx, Name, stored{Index: strings.TrimSpace(*v)}); err != nil {
				return err
			}
		}
		go m.refresh(context.Background())
		return nil
	case strings.HasPrefix(action, "install:"):
		name := strings.TrimPrefix(action, "install:")
		m.mu.Lock()
		busy := m.jobs[name] != ""
		if !busy {
			m.jobs[name], m.notes[name] = "正在下载…", ""
		}
		m.mu.Unlock()
		if !busy {
			go m.install(name)
		}
		return nil
	}
	return fmt.Errorf("unknown action %q", action)
}

// install downloads the best version of name, checks it against the index
// and the trusted keys, and hands it to Alcove.
func (m *market) install(name string) {
	m.render()
	note, err := m.fetchAndInstall(name)
	m.mu.Lock()
	delete(m.jobs, name)
	if err != nil {
		note = "没装上：" + err.Error()
	}
	m.notes[name] = note
	m.mu.Unlock()
	if installed, err := m.listInstalled(context.Background()); err == nil {
		m.mu.Lock()
		m.installed = installed
		m.mu.Unlock()
	}
	m.render()
}

func (m *market) fetchAndInstall(name string) (string, error) {
	m.mu.Lock()
	src, ix, keys, was := m.src, m.ix, m.keys, m.installed[name]
	m.mu.Unlock()
	if ix == nil {
		return "", errors.New("还没有读到索引")
	}
	var v *index.Version
	for _, p := range ix.Plugins {
		if p.Name == name {
			v, _ = m.best(p)
		}
	}
	if v == nil {
		return "", errors.New("索引里没有适合这个 Alcove 的版本")
	}
	dir, err := os.MkdirTemp("", "dovetail-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "package.tgz")
	if err := download(src, v.URL, path, v.Size+1); err != nil {
		return "", err
	}
	sha, size, err := signing.DigestFile(path)
	if err != nil {
		return "", err
	}
	if sha != v.SHA256 || size != v.Size {
		return "", errors.New("下载的包和索引记录的不一致")
	}
	if err := download(src, v.SigURL, path+".sig", 4096); err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path + ".sig")
	if err != nil {
		return "", err
	}
	sig, err := signing.ParsePackageSignature(raw)
	if err == nil {
		_, err = signing.VerifyPackage(sig, sha, keys)
	}
	if err != nil {
		return "", fmt.Errorf("包签名不可信：%w", err)
	}
	// A signed index entry may still point at another signed package.
	p, err := pkgfile.Read(path)
	if err != nil {
		return "", err
	}
	if p.Manifest.Name != name || p.Manifest.Version != v.Version {
		return "", fmt.Errorf("下载的包是 %s@%s，索引里是 %s@%s", p.Manifest.Name, p.Manifest.Version, name, v.Version)
	}

	m.mu.Lock()
	m.jobs[name] = "请在上方确认"
	m.mu.Unlock()
	m.render()
	// No deadline: Alcove answers after the user decided and the install
	// finished.
	res, err := m.h.PluginsInstall(context.Background(), path)
	switch {
	case err != nil:
		return "", err
	case !res.Installed:
		return "", nil
	case was != "":
		return "已更新到 " + res.Version, nil
	}
	return "已安装 " + res.Version, nil
}

// download copies ref (relative to the index) to path, reading at most
// limit bytes.
func download(src *index.Source, ref, path string, limit int64) error {
	if limit <= 0 || limit > maxPackage {
		limit = maxPackage
	}
	r, err := src.Fetch(ref)
	if err != nil {
		return fmt.Errorf("下载 %s：%w", ref, err)
	}
	defer r.Close()
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, io.LimitReader(r, limit)); err != nil {
		f.Close()
		return fmt.Errorf("下载 %s：%w", ref, err)
	}
	return f.Close()
}

// best is the newest version of p this Alcove can run, and
// the newest version overall.
func (m *market) best(p index.Plugin) (fit *index.Version, newest *index.Version) {
	var fitV, newV *semver.Version
	for i := range p.Versions {
		v := &p.Versions[i]
		sv, err := semver.NewVersion(v.Version)
		if err != nil {
			continue
		}
		if newV == nil || compareVersions(sv, newV) > 0 {
			newest, newV = v, sv
		}
		if m.runs(v) && (fitV == nil || compareVersions(sv, fitV) > 0) {
			fit, fitV = v, sv
		}
	}
	return fit, newest
}

// runs reports whether v declares compatibility with this Alcove. Alcove checks again
// before installing; this only keeps the page from offering what it would
// refuse.
func (m *market) runs(v *index.Version) bool {
	return v.Alcove != nil && inRange(m.hello.AlcoveVersion, v.Alcove.Host)
}

func newer(a, b string) bool {
	va, err1 := semver.NewVersion(a)
	vb, err2 := semver.NewVersion(b)
	return err1 == nil && err2 == nil && compareVersions(va, vb) > 0
}

// row is one plugin as the page lists it.
type row struct {
	name, desc string
	fit        *index.Version
	newest     *index.Version
	installed  string
	rank       int // 0 update, 1 not installed, 2 up to date, 3 cannot run here
}

func (m *market) rows() []row {
	var out []row
	if m.ix == nil {
		return nil
	}
	for _, p := range m.ix.Plugins {
		fit, newest := m.best(p)
		if newest == nil {
			continue
		}
		r := row{name: p.Name, desc: newest.Description, fit: fit, newest: newest, installed: m.installed[p.Name]}
		switch {
		case fit == nil:
			r.rank = 3
		case r.installed == "":
			r.rank = 1
		case newer(fit.Version, r.installed):
			r.rank = 0
		default:
			r.rank = 2
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].rank != out[j].rank {
			return out[i].rank < out[j].rank
		}
		return out[i].name < out[j].name
	})
	return out
}

type field map[string]any

type section struct {
	Title       string  `json:"title,omitempty"`
	Caption     string  `json:"caption,omitempty"`
	Description string  `json:"description,omitempty"`
	Display     string  `json:"display,omitempty"`
	Icon        string  `json:"icon,omitempty"`
	Fields      []field `json:"fields"`
}

// page is the settings_page contribution.
func (m *market) page() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	// A short state goes under the address's label; what the user has to
	// act on stays above it.
	help, problem := "", ""
	switch {
	case m.loading:
		help = "正在读取…"
	case m.err != "":
		problem = "读取失败：" + m.err
	case m.loc == "":
		problem = "还没有设置索引地址。填插件索引的网址（index.json 或它所在的目录），或者本机的镜像文件夹（离线导入），然后保存。"
	case m.ix != nil:
		help = fmt.Sprintf("%d 个插件 · %s 读取", len(m.ix.Plugins), m.loaded.Local().Format("1月2日 15:04"))
	}
	sections := []section{{
		Description: problem,
		Fields: []field{
			{"id": "index", "type": "text", "label": "索引地址", "help": help, "placeholder": "https://…/index.json 或本机文件夹", "value": m.loc},
			{"id": "refresh", "type": "button", "label": "刷新"},
		},
	}}
	for _, r := range m.rows() {
		lines := []string{r.name}
		facts := "最新 " + r.newest.Version
		if r.installed != "" {
			facts += " · 已安装 " + r.installed
		}
		if r.rank == 3 {
			facts += " · 需要更新 Alcove 才能安装"
		}
		lines = append(lines, facts)
		var fields []field
		switch job, note := m.jobs[r.name], m.notes[r.name]; {
		case job != "":
			lines = append(lines, job)
		default:
			if note != "" {
				lines = append(lines, note)
			}
			switch r.rank {
			case 0:
				fields = append(fields, field{"id": "install:" + r.name, "type": "button", "label": "更新", "style": "primary"})
			case 1:
				fields = append(fields, field{"id": "install:" + r.name, "type": "button", "label": "安装", "style": "primary"})
			}
		}
		if fields == nil {
			fields = []field{}
		}
		short := r.name[strings.LastIndex(r.name, "/")+1:]
		sections = append(sections, section{Title: short, Caption: strings.Join(lines, "\n"), Description: r.desc, Display: "card", Icon: "puzzle", Fields: fields})
	}
	// 刷新 saves the address too: the page needs no 保存.
	return map[string]any{"id": pageID, "type": "settings_page", "title": "插件市场", "submit": false, "sections": sections}
}

// nav is the sidebar entry; it counts the updates waiting.
func (m *market) nav() map[string]any {
	title := "插件市场"
	m.mu.Lock()
	n := 0
	for _, r := range m.rows() {
		if r.rank == 0 {
			n++
		}
	}
	m.mu.Unlock()
	if n > 0 {
		title = fmt.Sprintf("插件市场 · %d 个更新", n)
	}
	return map[string]any{"id": navID, "type": "sidebar_item", "title": title, "icon": "puzzle", "viewId": pageID}
}

func (m *market) render() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.h.UIUpdate(ctx, pageID, m.page()); err != nil {
		m.h.Log("warn", "update the market page: "+err.Error())
	}
	if err := m.h.UIUpdate(ctx, navID, m.nav()); err != nil {
		m.h.Log("warn", "update the market entry: "+err.Error())
	}
}
