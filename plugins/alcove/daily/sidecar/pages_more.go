package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/daily/internal/host"
)

// The pages added with to-dos, persona, skills and message channels.

// pages are the settings pages, in the order the pages are listed next to the conversation.
func pages(v host.View) []map[string]any {
	return []map[string]any{todosPage(v), remindersPage(v), memoryPage(v), personaPage(v), skillsPage(v), channelsPage(v)}
}

func todosPage(v host.View) map[string]any {
	sections := []map[string]any{{
		"title":       "添加待办",
		"description": "也可以直接在对话里说「加个待办：周五前交报销单」。每日简报会列出没做完的待办，逾期的排在前面。",
		"fields": []map[string]any{
			{"id": "text", "type": "text", "label": "待办", "placeholder": "比如：周五前交报销单"},
			button("add", "添加", "primary"),
		},
	}}
	now := time.Now()
	var open, done []host.Todo
	for _, t := range v.Todos {
		if t.DoneAt == "" {
			open = append(open, t)
		} else {
			done = append(done, t)
		}
	}
	if len(open) == 0 {
		sections = append(sections, map[string]any{"title": "没有未完成的待办", "description": "做完的待办会在下面保留一周。"})
	}
	for _, t := range open {
		var desc []string
		if due, err := time.Parse(time.RFC3339Nano, t.Due); err == nil {
			d := "截止 " + dayTime(due, now)
			if due.Before(now) {
				d = "⚠️ 已逾期 · " + d
			}
			desc = append(desc, d)
		}
		if t.Note != "" {
			desc = append(desc, clip(t.Note, 120))
		}
		sections = append(sections, map[string]any{
			"title":       clip(t.Text, 60),
			"description": strings.Join(desc, " · "),
			"fields":      []map[string]any{button("done:"+t.ID, "完成", "primary"), button("remove:"+t.ID, "删除", "danger")},
		})
	}
	for _, t := range done {
		desc := "已完成"
		if at, err := time.Parse(time.RFC3339Nano, t.DoneAt); err == nil {
			desc += " · " + dayTime(at, now)
		}
		sections = append(sections, map[string]any{
			"title":       "✓ " + clip(t.Text, 60),
			"description": desc,
			"fields":      []map[string]any{button("reopen:"+t.ID, "重新打开", ""), button("remove:"+t.ID, "删除", "danger")},
		})
	}
	return map[string]any{"id": "todos", "type": "settings_page", "title": "待办", "submit": false, "sections": sections}
}

func personaPage(v host.View) map[string]any {
	p := v.Persona
	choices := func(list []host.Choice) []map[string]string {
		out := []map[string]string{{"value": "", "label": "不指定"}}
		for _, c := range list {
			out = append(out, map[string]string{"value": c.Value, "label": c.Label})
		}
		return out
	}
	return map[string]any{
		"id": "persona", "type": "settings_page", "title": "人设与风格",
		"sections": []map[string]any{
			{
				"title":       "它是谁",
				"description": "名字会用在对话页的欢迎语里；改动从下一句话开始生效。",
				"fields": []map[string]any{
					{"id": "name", "type": "text", "label": "它的名字", "placeholder": "日常助手", "value": p.Name},
					{"id": "call", "type": "text", "label": "怎么称呼你", "placeholder": "比如：小王、老板", "value": p.Call},
				},
			},
			{
				"title": "说话风格",
				"fields": []map[string]any{
					{"id": "tone", "type": "select", "label": "语气", "value": p.Tone, "options": choices(host.Tones)},
					{"id": "length", "type": "select", "label": "回答长度", "value": p.Length, "options": choices(host.Lengths)},
					{"id": "emoji", "type": "toggle", "label": "可以用 emoji", "value": p.Emoji},
					{"id": "extra", "type": "text", "label": "其他要求", "placeholder": "比如：涉及金额时写出具体数字；英文术语保留原文", "value": p.Extra},
				},
			},
			presetSection(v.Soul),
			soulSection(v.Soul),
		},
	}
}

// presetSection switches SOUL.md to a ready-made character.
func presetSection(s host.Soul) map[string]any {
	var lines []string
	options := []map[string]string{}
	current := host.PresetOf(s.Text)
	if current == "" {
		options = append(options, map[string]string{"value": "", "label": "（现在是自己写的）"})
	}
	for _, p := range host.Presets {
		lines = append(lines, fmt.Sprintf("· %s（%s）：%s", p.Name, p.Label, p.Blurb))
		options = append(options, map[string]string{"value": p.ID, "label": p.Name + " · " + p.Label})
	}
	return map[string]any{
		"title":       "换个性格",
		"description": strings.Join(lines, "\n") + "\n换上后人设全文会整篇替换（从相处中学到的说话方式会保留），语气和回答长度回到「不指定」，由人设决定；名字换成预设自带的（你自己起的名字不变），称呼不变。",
		"fields": []map[string]any{
			{"id": "preset", "type": "select", "label": "预设人设", "value": current, "options": options},
			button("preset", "换成这个人设", ""),
		},
	}
}

// soulSection edits SOUL.md, the long persona; a hand edit of the file
// shows here too.
func soulSection(s host.Soul) map[string]any {
	desc := fmt.Sprintf("一开始是内置的默认人设，可以从上面的预设换一个，想写得更细就改这里：性格、口头禅、背景、什么话不说……最多 %d 个字，和上面的设置一起交给助手，只影响它怎么说话，不改变它能做什么。也可以直接编辑 %s，保存后几秒内生效。", host.SoulLimit, s.Path)
	if s.Error != "" {
		desc += "\n⚠️ " + s.Error
	}
	return map[string]any{
		"title":       "人设全文（SOUL.md）",
		"description": desc,
		"fields": []map[string]any{
			{"id": "soul", "type": "textarea", "label": "人设全文", "value": s.Text,
				"placeholder": "比如：\n你是一个耐心、有点话痨的助手，说话像老朋友。\n遇到我拖延时会温和地催一下。\n不讲大道理，不用“亲”之类的称呼。"},
		},
	}
}

func skillsPage(v host.View) map[string]any {
	sections := []map[string]any{
		{
			"title":       "新建技能",
			"description": "技能是一段写好的做法：你说的事和「什么时候用」对上时，助手会照着「怎么做」去做。",
			"fields": []map[string]any{
				{"id": "name", "type": "text", "label": "技能名", "placeholder": "weekly-report（小写字母、数字、连字符）"},
				{"id": "when", "type": "text", "label": "什么时候用", "placeholder": "我让你写周报时"},
				{"id": "how", "type": "text", "label": "怎么做", "placeholder": "按「本周完成 / 进行中 / 下周计划」三段写，每段不超过 5 条"},
				button("create", "新建", "primary"),
			},
		},
		{
			"title":       "从文件夹添加",
			"description": "选一个带 SKILL.md 的技能文件夹，会复制一份给助手用（符号链接不会复制，最大 5 MB）。",
			"fields": []map[string]any{
				{"id": "path", "type": "text", "label": "文件夹路径", "placeholder": "~/Downloads/my-skill"},
				button("import", "添加", ""),
			},
		},
	}
	for _, p := range v.Proposals {
		sections = append(sections, map[string]any{
			"title":       "💡 建议的技能：" + p.Name,
			"description": "来由：" + p.Why + "\n什么时候用：" + p.Description + "\n\n" + p.Body,
			"fields":      []map[string]any{button("take:"+p.ID, "收下", "primary"), button("decline:"+p.ID, "不要", "")},
		})
	}
	var own, shared int
	for _, s := range v.Skills {
		sec := map[string]any{"title": s.Name, "description": clip(s.Description, 200)}
		if s.Shared {
			shared++
			sec["description"] = clip(s.Description, 200) + "\n来自 ~/.agents/skills，和你的其他智能体共用，在这里不能删除。"
		} else {
			own++
			sec["fields"] = []map[string]any{button("delete:"+s.Name, "删除", "danger")}
		}
		sections = append(sections, sec)
	}
	if own+shared == 0 {
		sections = append(sections, map[string]any{"title": "还没有技能", "description": "新建或添加的技能会列在这里。"})
	}
	return map[string]any{"id": "skills", "type": "settings_page", "title": "技能", "submit": false, "sections": sections}
}

func channelsPage(v host.View) map[string]any {
	l := v.Lark
	status := l.Status
	if status == "" {
		status = "未启用"
	}
	if l.Error {
		status = "⚠️ " + status
	}
	bind := "还没有绑定。"
	switch {
	case l.Owner != "":
		bind = "已绑定：只接收绑定的人发给机器人的私聊消息。"
	case l.On && l.Code != "":
		bind = fmt.Sprintf("在飞书里私聊你的机器人，发送绑定码 %s 完成绑定。", l.Code)
	}
	fields := []map[string]any{
		{"id": "on", "type": "toggle", "label": "启用飞书", "value": l.On},
		{"id": "mirror", "type": "toggle", "label": "提醒也发到飞书", "value": l.Mirror},
		{"id": "cli", "type": "text", "label": "lark-cli 路径", "placeholder": "留空优先使用 Alcove 管理的版本", "value": l.CLI,
			"help": "飞书应用的凭据只保存在 lark-cli 自己的配置里。需要先运行 lark-cli config init，再运行 lark-cli config strict-mode bot。"},
		button("lark", "保存", "primary"),
	}
	sections := []map[string]any{
		{"title": "Alcove 对话", "description": "一直可用：就是旁边的对话页。"},
		{
			"title":       "飞书",
			"description": "在飞书里私聊你自己的飞书机器人，和在这里跟助手说话一样。\n状态：" + status + "\n" + bind,
			"fields":      fields,
		},
	}
	if l.Owner != "" {
		sections = append(sections, map[string]any{
			"title": "解除飞书绑定", "description": "解除后会生成新的绑定码，需要重新在飞书里发送。",
			"fields": []map[string]any{button("unbind", "解除绑定", "danger")},
		})
	}
	sections = append(sections,
		imSection(host.QQ, "QQ", "在浏览器连接 QQ 机器人，再在 QQ 私聊里绑定。", v.QQ),
		imSection(host.WeChat, "微信", "在浏览器用微信扫码，再在微信私聊里绑定。", v.WeChat),
	)
	return map[string]any{"id": "channels", "type": "settings_page", "title": "消息通道", "submit": false, "sections": sections}
}

func imSection(channel, title, help string, v host.IMView) map[string]any {
	status := v.Status
	if v.Error {
		status = "⚠️ " + status
	}
	description := help + "\n状态：" + status
	if !v.Pairing {
		switch {
		case v.Bound:
			description += "\n已绑定，只接收绑定人的私聊。"
		case v.Code != "":
			description += fmt.Sprintf("\n在%s私聊里发送绑定码 %s。", title, v.Code)
		}
	}
	var actions []map[string]any
	if v.Pairing {
		actions = append(actions, button(channel+":cancel-pair", "取消连接", ""))
	} else {
		label := "连接"
		if v.Configured {
			label = "重新连接"
		}
		actions = append(actions, button(channel+":pair", label, "primary"))
		if v.Configured {
			if !v.Expired {
				if v.On {
					actions = append(actions, button(channel+":pause", "暂停", ""))
				} else {
					actions = append(actions, button(channel+":resume", "恢复", ""))
				}
			}
			actions = append(actions, button(channel+":unbind", "解除绑定", "danger"))
		} else if v.Removing {
			actions = append(actions, button(channel+":unbind", "重试清除凭据", "danger"))
		}
	}
	return map[string]any{"title": title, "description": description, "fields": actions}
}

func dayTime(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	switch t.Format(time.DateOnly) {
	case now.Format(time.DateOnly):
		return "今天 " + t.Format("15:04")
	case now.AddDate(0, 0, 1).Format(time.DateOnly):
		return "明天 " + t.Format("15:04")
	case now.AddDate(0, 0, -1).Format(time.DateOnly):
		return "昨天 " + t.Format("15:04")
	}
	return t.Format("01-02 15:04")
}

// introFor is the conversation view's introduction, named after the
// persona.
func introFor(v host.View) map[string]any {
	name := v.Persona.Name
	if name == "" {
		name = "日常助手"
	}
	out := map[string]any{}
	for k, val := range intro {
		out[k] = val
	}
	out["title"] = "你好，我是" + name
	return out
}
