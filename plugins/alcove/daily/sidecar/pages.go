package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/daily/internal/host"
)

// The conversation view's introduction and the settings pages the person
// manages the bot with (Alcove declarative UI schema v1). Pages are
// sent whole on every change (ui.update).

// intro is what the empty conversation view shows; each suggestion fills
// the input, and they stay above it as chips.
var intro = map[string]any{
	"id": "intro", "type": "inbox_intro",
	"title": "你好，我是 Index",
	"body": "我帮你记待办、定提醒、上网查资料，每天早上给你一份简报。提醒到点会弹出系统通知，可以直接点「完成」或「稍后提醒」。需要改文件或跑命令的事，我会先问你在哪个工作区里做，你同意了才开始。\n\n" +
		"待办、提醒、记忆、技能和飞书通道，都在上方的页面里管理；我的名字和说话方式在 Alcove 设置 › SOUL 里改。",
	"suggestions": []map[string]string{
		{"label": "加个待办", "text": "加个待办：周五前交报销单"},
		{"label": "定个提醒", "text": "明天早上 9 点提醒我交周报"},
		{"label": "每天重复", "text": "每个工作日下午 6 点提醒我写日报"},
		{"label": "查一查", "text": "帮我查一下明天北京的天气"},
		{"label": "记住一件事", "text": "记住：我每周三下午固定开组会"},
		{"label": "今天有什么", "text": "今天我有哪些提醒和待办？"},
	},
}

func button(id, label, style string) map[string]any {
	return map[string]any{"id": id, "type": "button", "label": label, "style": style}
}

// briefingTimes are the times the daily briefing can come at.
func briefingTimes() []map[string]string {
	var out []map[string]string
	for m := 6 * 60; m <= 11*60; m += 30 {
		t := fmt.Sprintf("%02d:%02d", m/60, m%60)
		out = append(out, map[string]string{"value": t, "label": "每天 " + t})
	}
	return out
}

func remindersPage(v host.View) map[string]any {
	at := v.Briefing.Time
	if at == "" {
		at = "08:00"
	}
	sections := []map[string]any{{
		"title":       "每日简报",
		"description": "到点后我把今天的提醒、还在进行的事和要跟进的事整理好发到对话里。电脑睡着时错过的，醒来后当天补发。",
		"fields": []map[string]any{
			{"id": "on", "type": "toggle", "label": "每天给我简报", "value": v.Briefing.On},
			{"id": "time", "type": "select", "label": "时间", "value": at, "options": briefingTimes()},
			button("briefing", "保存", "primary"),
		},
	}}
	for _, s := range v.Snoozes {
		sections = append(sections, map[string]any{
			"title":       "⏰ " + clip(s.Text, 60),
			"description": "稍后提醒 · " + when(s.At.UTC().Format(time.RFC3339Nano), "Local"),
			"fields":      []map[string]any{button("unsnooze:"+s.ID, "取消", "danger")},
		})
	}
	if len(v.Schedules) == 0 && len(v.Snoozes) == 0 {
		sections = append(sections, map[string]any{
			"title":       "还没有提醒",
			"description": "在对话里说「下午 3 点提醒我回电话」或「每周一上午 10 点提醒我开周会」，定好的提醒会列在这里。",
		})
	}
	for _, s := range v.Schedules {
		title := strings.TrimSpace(s.Action.Text)
		if s.Note != "" {
			title = s.Note
		}
		kind := "提醒"
		if s.Action.Kind == "trigger" {
			kind = "到点让我处理"
		}
		desc := []string{"下次 " + when(s.At, s.Timezone), kind}
		if r := repeatText(s.Recurrence); r != "" {
			desc = append(desc, r)
		}
		if s.Note != "" && s.Action.Text != "" {
			desc = append(desc, clip(s.Action.Text, 80))
		}
		sections = append(sections, map[string]any{
			"title":       clip(title, 60),
			"description": strings.Join(desc, " · "),
			"fields":      []map[string]any{button("cancel:"+s.ID, "取消", "danger")},
		})
	}
	return map[string]any{"id": "reminders", "type": "settings_page", "title": "提醒与日程", "submit": false, "sections": sections}
}

func memoryPage(v host.View) map[string]any {
	sections := []map[string]any{{
		"title":       "闲时整理",
		"description": "每天最多一次：你和我聊过、之后又安静了半小时，我会合并重复的记忆、以新的为准处理矛盾、删掉过期的一次性事项，每项改动 7 天内都能撤销。也会从你反复让我做的事里起草技能，你收下才生效。",
		"fields": []map[string]any{
			{"id": "memory", "type": "toggle", "label": "闲时整理记忆", "value": !v.Tidy.Off},
			{"id": "skills", "type": "toggle", "label": "建议沉淀技能", "value": !v.Tidy.SkillsOff},
			button("tidy", "保存", "primary"),
		},
	}}
	sections = append(memorySections(v), sections...)
	sections = append(sections, diarySections(v.Diary)...)
	sections = append(sections, tidySections(v.TidyLog)...)
	sections = append(sections, learnSections(v.Learn)...)
	sections = append(sections, exportSection(v))
	return map[string]any{"id": "memory", "type": "settings_page", "title": "记忆", "submit": false, "sections": sections}
}

// memorySections are 常记, the search box, adding one, and the memories
// (those matching the search), each editable in place (ADR 0010 3.3).
func memorySections(v host.View) []map[string]any {
	var pinned, rest []host.Memory
	for _, m := range v.Memories {
		if v.MemoryQuery != "" && !host.MatchMemory(m, v.MemoryQuery) {
			continue
		}
		if m.Pinned {
			pinned = append(pinned, m)
		} else {
			rest = append(rest, m)
		}
	}
	out := []map[string]any{{
		"title":       "常记",
		"description": "常记的事我每一句都会带着，比如作息、称呼、长期的约定。其余的记忆按话题挑相关的几条带上，更早的对话需要时我去翻记录。",
	}}
	for _, m := range pinned {
		out = append(out, memorySection("📌 ", m))
	}
	if len(pinned) == 0 {
		out[0]["description"] = out[0]["description"].(string) + "\n还没有常记的事：在下面任一条记忆上打开「常记」。"
	}
	search := []map[string]any{{"id": "q", "type": "text", "label": "搜索", "value": v.MemoryQuery}, button("search", "搜索", "primary")}
	if v.MemoryQuery != "" {
		search = append(search, button("search-clear", "清除", ""))
	}
	out = append(out, map[string]any{"title": "记忆", "description": "我记住的事实：人、偏好、账号、计划和约定。改了的我会记成新的一条，删掉的一周内还能在整理记录里找回。", "fields": search},
		map[string]any{"title": "添加一条", "fields": []map[string]any{
			{"id": "new-label", "type": "text", "label": "标题", "value": ""},
			{"id": "new-text", "type": "textarea", "label": "内容", "value": ""},
			{"id": "new-pin", "type": "toggle", "label": "常记", "value": false},
			button("add", "添加", "primary"),
		}})
	if len(v.Memories) == 0 {
		out = append(out, map[string]any{
			"title":       "还没有记住什么",
			"description": "在对话里说「记住：……」，或者我在聊天中发现值得记下的偏好和约定时，会记在这里。删掉的我就不再用。",
		})
	} else if len(pinned)+len(rest) == 0 {
		out = append(out, map[string]any{"title": "没有找到", "description": "没有哪条记忆同时包含「" + v.MemoryQuery + "」里的每个词。"})
	}
	shown := rest
	if len(shown) > memoryShown {
		shown = shown[:memoryShown]
		out = append(out, map[string]any{"title": fmt.Sprintf("还有 %d 条", len(rest)-memoryShown),
			"description": fmt.Sprintf("这里列出最新的 %d 条，更早的用上面的搜索找。", memoryShown)})
	}
	for _, m := range shown {
		out = append(out, memorySection("", m))
	}
	return out
}

// memoryShown and diaryShown are how many memories (besides 常记) and days
// the 记忆 page lists; search finds the rest, the export has all.
const (
	memoryShown = 200
	diaryShown  = 60
)

// exportSection offers the Markdown export of memories, 关于我 and diary.
func exportSection(v host.View) map[string]any {
	desc := "把记忆、关于我和日记导出成一个 Markdown 文件，放在「下载」文件夹里。"
	switch {
	case v.Exporting:
		desc += "\n正在导出……"
	case v.ExportError != "":
		desc += "\n导出没有成功：" + v.ExportError
	case v.Exported != "":
		desc += "\n上次导出：" + v.Exported
	}
	return map[string]any{"title": "导出", "description": desc, "fields": []map[string]any{button("export", "导出", "")}}
}

func memorySection(mark string, m host.Memory) map[string]any {
	title := m.Label
	if title == "" {
		title = "记忆"
	}
	var desc []string
	if t, err := time.Parse(time.RFC3339Nano, m.At); err == nil {
		desc = append(desc, "记于 "+t.Local().Format("2006-01-02 15:04"))
	}
	if from := memorySource(m.By); from != "" {
		desc = append(desc, from)
	}
	if ws, ok := strings.CutPrefix(m.Scope, "workspace:"); ok {
		desc = append(desc, "只用于工作区 "+ws)
	}
	return map[string]any{
		"title":       mark + clip(title, 60),
		"description": strings.Join(desc, " · "),
		"fields": []map[string]any{
			{"id": "label:" + m.ID, "type": "text", "label": "标题", "value": m.Label},
			{"id": "text:" + m.ID, "type": "textarea", "label": "内容", "value": m.Text},
			{"id": "pin:" + m.ID, "type": "toggle", "label": "常记", "value": m.Pinned},
			button("save:"+m.ID, "保存", "primary"),
			button("forget:"+m.ID, "删除", "danger"),
		},
	}
}

// memorySource says where a memory came from, by its writer (memory.sync by).
func memorySource(by string) string {
	source, _, _ := strings.Cut(by, ":")
	switch {
	case by == "host:owner":
		return "你在这里写的"
	case strings.HasPrefix(by, "tidy:"):
		return "闲时整理合并的"
	case source == "chat":
		return "在 Alcove 对话里说的"
	case source == "lark":
		return "在飞书里说的"
	case source == "qq":
		return "在 QQ 里说的"
	case source == "wechat":
		return "在微信里说的"
	case source == "engine", source == "":
		return ""
	}
	return "来自 " + source
}

// diarySections are the 日记: a summary per day, newest first, each with
// 「忘掉这一天」.
func diarySections(days []host.DiaryDay) []map[string]any {
	out := []map[string]any{{
		"title": "日记",
		"description": "每天聊过什么，我整理对话时按天写成摘要。「忘掉这一天」会删掉那天记下的记忆和摘要，那天的对话不再被我检索、也不再带进对话；" +
			"原始记录作为审计留在这台电脑上。",
	}}
	if len(days) == 0 {
		out[0]["description"] = out[0]["description"].(string) + "\n还没有日记。"
	}
	if len(days) > diaryShown {
		days = days[:diaryShown]
	}
	for _, d := range days {
		title := d.Day
		if t, err := time.ParseInLocation(time.DateOnly, d.Day, time.Local); err == nil {
			title += " 周" + []string{"日", "一", "二", "三", "四", "五", "六"}[t.Weekday()]
		}
		desc := d.Text
		if desc == "" {
			desc = fmt.Sprintf("这天有 %d 条对话，还没整理成摘要。", d.Messages)
		}
		out = append(out, map[string]any{
			"title":       "📔 " + title,
			"description": desc,
			"fields":      []map[string]any{button("forget-day:"+d.Day, "忘掉这一天", "danger")},
		})
	}
	return out
}

// learnSections are the 学习 part: the switches, the timed-task and
// persona cards still waiting, and the profile entries (关于我) with 删除,
// those removed in the last week with 恢复. Only the personal bot in an
// Alcove with personal context learns.
func learnSections(l host.LearnView) []map[string]any {
	if !l.Available {
		return nil
	}
	out := []map[string]any{{
		"title": "学习你的习惯",
		"description": "整理时我也会从你的使用里学：你反复表现出或明确要求过的工作偏好，记成「关于我」，个人工作区里的编程助手都会照着做，立即生效，可以在下面删掉；" +
			"想改我说话的方式或想加定时任务时，会先发卡片问你。学到的东西只存在这台电脑上，组织工作区的对话不会被读取。",
		"fields": []map[string]any{
			{"id": "learn", "type": "toggle", "label": "学习我的习惯", "value": !l.Off},
			{"id": "workspaces", "type": "toggle", "label": "也读个人工作区里的对话", "value": !l.WorkspacesOff},
			button("learn", "保存", "primary"),
		},
	}}
	for _, p := range l.Proposals {
		title, desc := "💡 说话方式建议", p.Change
		if p.Kind == "automation" {
			title, desc = "💡 定时任务建议", p.Text+"\n"+when(p.Time, p.Timezone)
			if r := repeatText(p.Recurrence); r != "" {
				desc += " · " + r
			}
		}
		out = append(out, map[string]any{
			"title":       title,
			"description": desc + "\n来由：" + p.Why,
			"fields":      []map[string]any{button("learn-take:"+p.ID, "收下", "primary"), button("learn-decline:"+p.ID, "不要", "")},
		})
	}
	var removed []host.ProfileItem
	for _, it := range l.Profile {
		if it.RemovedAt != "" {
			removed = append(removed, it)
			continue
		}
		desc := "来由：" + it.Why
		if t, err := time.Parse(time.RFC3339Nano, it.At); err == nil {
			desc += "\n学于 " + t.Local().Format("2006-01-02 15:04")
		}
		out = append(out, map[string]any{
			"title":       "关于我 · " + clip(it.Text, 60),
			"description": it.Text + "\n" + desc,
			"fields":      []map[string]any{button("profile-off:"+it.ID, "删除", "danger")},
		})
	}
	for _, it := range removed {
		out = append(out, map[string]any{
			"title":       "已删除 · " + clip(it.Text, 60),
			"description": "删除后不再交给编程助手，一周内可以恢复。",
			"fields":      []map[string]any{button("profile-on:"+it.ID, "恢复", "")},
		})
	}
	return out
}

// tidySections lists the recent tidy changes, each with 撤销.
func tidySections(log []host.TidyRecord) []map[string]any {
	var out []map[string]any
	for _, r := range log {
		var from []string
		for _, m := range r.From {
			from = append(from, "「"+clip(m.Label+"："+m.Text, 80)+"」")
		}
		var title, desc string
		switch r.Kind {
		case "merge":
			title = "🧹 合并为「" + clip(r.Label, 40) + "」"
			desc = r.Text + "\n原来是 " + strings.Join(from, "、")
		case "add":
			title = "🧹 从对话里记下「" + clip(r.Label, 40) + "」"
			desc = r.Text
		default:
			title = "🧹 删除 " + strings.Join(from, "")
			desc = "原因：" + r.Reason
		}
		desc += "\n整理于 " + r.At.Local().Format("01-02 15:04")
		sec := map[string]any{"title": clip(title, 80), "description": desc}
		if r.Undone {
			sec["description"] = desc + " · 已撤销"
		} else {
			sec["fields"] = []map[string]any{button("undo:"+r.ID, "撤销", "")}
		}
		out = append(out, sec)
	}
	return out
}

// when is a schedule's time in its zone, as the person reads it.
func when(at, tz string) string {
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return at
	}
	if loc, err := time.LoadLocation(tz); err == nil {
		t = t.In(loc)
	} else {
		t = t.Local()
	}
	now := time.Now().In(t.Location())
	day := t.Format("01-02")
	switch t.Format(time.DateOnly) {
	case now.Format(time.DateOnly):
		day = "今天"
	case now.AddDate(0, 0, 1).Format(time.DateOnly):
		day = "明天"
	}
	return day + " " + t.Format("15:04")
}

// repeatText says an RRULE subset (HOST-INTERFACE.md section 5) in words.
func repeatText(rule string) string {
	if rule == "" {
		return ""
	}
	parts := map[string]string{}
	for _, kv := range strings.Split(rule, ";") {
		if k, v, ok := strings.Cut(kv, "="); ok {
			parts[k] = v
		}
	}
	every := parts["INTERVAL"]
	if every == "1" {
		every = ""
	}
	days := map[string]string{"MO": "一", "TU": "二", "WE": "三", "TH": "四", "FR": "五", "SA": "六", "SU": "日"}
	switch parts["FREQ"] {
	case "DAILY":
		if every != "" {
			return "每 " + every + " 天"
		}
		return "每天"
	case "WEEKLY":
		var ds []string
		for _, d := range strings.Split(parts["BYDAY"], ",") {
			if n := days[d]; n != "" {
				ds = append(ds, n)
			}
		}
		head := "每周"
		if every != "" {
			head = "每 " + every + " 周"
		}
		if len(ds) == 5 && parts["BYDAY"] == "MO,TU,WE,TH,FR" {
			return "每个工作日"
		}
		if len(ds) > 0 {
			return head + strings.Join(ds, "、")
		}
		return head
	case "MONTHLY":
		if every != "" {
			return "每 " + every + " 个月"
		}
		return "每月"
	}
	return "重复"
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
