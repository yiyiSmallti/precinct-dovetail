package host

import (
	"bufio"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Skills the bot can use: folders with a SKILL.md, which the engine's
// skill-filesystem plugin reads from the bot workspace's .dsh/skills (the
// person's own, managed on the 技能 page) and from ~/.agents/skills (shared
// with their other agents, listed but not changed here). A turn process
// started after a change sees it.

// Skill is one skill folder.
type Skill struct {
	Name, Description string
	Shared            bool   // in ~/.agents/skills
	Dir               string // its folder
}

var skillName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// skillLimit caps what one imported skill folder may hold.
const skillLimit = 5 << 20

func (h *Host) skillsDir() string { return filepath.Join(h.cfg.BotDir, ".dsh", "skills") }

func sharedSkillsDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".agents", "skills")
}

// skillsLocked lists the bot's skills, then the shared ones.
func (h *Host) skillsLocked() []Skill {
	out := readSkills(h.skillsDir(), false)
	return append(out, readSkills(sharedSkillsDir(), true)...)
}

func readSkills(dir string, shared bool) []Skill {
	ents, _ := os.ReadDir(dir)
	var out []Skill
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		name, desc, err := skillHead(filepath.Join(dir, e.Name(), "SKILL.md"))
		if err != nil {
			continue
		}
		if name == "" {
			name = e.Name()
		}
		out = append(out, Skill{Name: name, Description: desc, Shared: shared, Dir: filepath.Join(dir, e.Name())})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// skillHead reads name and description from a SKILL.md's front matter.
func skillHead(path string) (name, desc string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, 64<<10))
	if !sc.Scan() || strings.TrimSpace(sc.Text()) != "---" {
		return "", "", fmt.Errorf("SKILL.md 要以 --- 开头的 front matter 写 name 和 description")
	}
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "---" {
			if desc == "" {
				return "", "", fmt.Errorf("SKILL.md 缺少 description")
			}
			return name, desc, nil
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if u, err := strconv.Unquote(v); err == nil && strings.HasPrefix(v, `"`) {
			v = u // as CreateSkill writes it
		} else {
			v = strings.Trim(v, `"'`)
		}
		switch strings.TrimSpace(k) {
		case "name":
			name = v
		case "description":
			desc = v
		}
	}
	return "", "", fmt.Errorf("SKILL.md 的 front matter 没有结束的 ---")
}

// CreateSkill writes a new skill from the page: when to use it and what to
// do, in the person's words.
func (h *Host) CreateSkill(name, desc, body string) error {
	name, desc, body = strings.TrimSpace(name), strings.Join(strings.Fields(desc), " "), strings.TrimSpace(body)
	if !skillName.MatchString(name) {
		return fmt.Errorf("技能名只能用小写字母、数字和连字符，比如 weekly-report")
	}
	if desc == "" || body == "" {
		return fmt.Errorf("要写清什么时候用和具体怎么做")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	dir := filepath.Join(h.skillsDir(), name)
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("已经有叫 %s 的技能了", name)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Quoted: the person's words may hold ": " or start with "#". Go's
	// escapes in a double-quoted string are valid YAML.
	text := fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n%s\n", name, strconv.Quote(desc), body)
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(text), 0o600); err != nil {
		os.RemoveAll(dir)
		return err
	}
	h.changedLocked()
	return nil
}

// ImportSkill copies a skill folder (one with a SKILL.md) into the bot's
// skills. Symlinks are skipped and the folder may hold at most skillLimit.
func (h *Host) ImportSkill(src string) error {
	src = strings.TrimSpace(src)
	if strings.HasPrefix(src, "~/") {
		home, _ := os.UserHomeDir()
		src = filepath.Join(home, src[2:])
	}
	if !filepath.IsAbs(src) {
		return fmt.Errorf("请填技能文件夹的完整路径")
	}
	src = filepath.Clean(src)
	if filepath.Base(src) == "SKILL.md" {
		src = filepath.Dir(src)
	}
	name, _, err := skillHead(filepath.Join(src, "SKILL.md"))
	if err != nil {
		return fmt.Errorf("%s 不是技能文件夹：%v", src, err)
	}
	if name == "" {
		name = filepath.Base(src)
	}
	if !skillName.MatchString(name) {
		return fmt.Errorf("技能名 %q 不合规：只能用小写字母、数字和连字符", name)
	}
	var size int64
	err = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			if size += info.Size(); size > skillLimit {
				return fmt.Errorf("技能文件夹超过 %d MB", skillLimit>>20)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	dst := filepath.Join(h.skillsDir(), name)
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("已经有叫 %s 的技能了，先删掉旧的再添加", name)
	}
	tmp := dst + ".adding"
	os.RemoveAll(tmp)
	if err := copyTree(src, tmp); err != nil {
		os.RemoveAll(tmp)
		return fmt.Errorf("复制技能失败：%v", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	h.changedLocked()
	return nil
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		to := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return os.MkdirAll(to, 0o700)
		case !d.Type().IsRegular():
			return nil // symlinks and devices stay behind
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		info, err := d.Info()
		if err != nil {
			return err
		}
		// Owner-only, but a helper script stays executable.
		out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600|info.Mode().Perm()&0o100)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
}

// RemoveSkill deletes one of the bot's own skills.
func (h *Host) RemoveSkill(name string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range readSkills(h.skillsDir(), false) {
		if s.Name == name {
			if err := os.RemoveAll(s.Dir); err != nil {
				return err
			}
			h.unshareSkillLocked(name)
			h.changedLocked()
			return nil
		}
	}
	return fmt.Errorf("no skill %q", name)
}
