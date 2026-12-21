package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

// /issue in a chat, a bot's or Index's own, files a 连廊 Issue from what the
// person typed: the first line is its title, the lines after it its
// description. cloister makes it as the 连廊 page's 新建 Issue form would,
// with that form's defaults (the project the page has open, the person as
// assignee, code into the project's first repository when it has one), and
// the chat gets a line saying what was made. The bot's model never sees the
// command, so it can neither change nor invent one: an Issue made this way
// goes out under the person's name without a proposal to confirm, which only
// their own typing may do.
//
// Ways it can go wrong, and what guards against each:
//   - a message that only mentions /issue files an Issue: only a message
//     that starts with the command word, followed by a space, a line break
//     or nothing, is one ("/issues", "看看 /issue" are not);
//   - Alcove delivers the same message twice (a resend after a lost reply)
//     and two Issues are made: an input id is handled once per run, and the
//     handler answers Alcove before cloister is asked, so a slow Cloister
//     never makes Alcove send it again;
//   - cloister is not running or the device is not in an organisation: the
//     chat says so instead of the message vanishing.

// issueCommand reads text as /issue: its title and description.
func issueCommand(text string) (title, body string, ok bool) {
	text = strings.TrimSpace(text)
	rest, found := strings.CutPrefix(text, "/issue")
	if !found || rest != "" && !strings.ContainsAny(rest[:1], " \t\n") {
		return "", "", false
	}
	rest = strings.TrimSpace(rest)
	title, body, _ = strings.Cut(rest, "\n")
	return strings.TrimSpace(title), strings.TrimSpace(body), true
}

// chatIssues are the inputs /issue was handled for in this run.
var chatIssues = struct {
	sync.Mutex
	seen map[string]bool
}{seen: map[string]bool{}}

// chatIssue files the Issue for input id in the background and posts what
// came of it with post.
func (p *plugin) chatIssue(id, title, body string, post func(context.Context, alcove.InboxItem) error) {
	chatIssues.Lock()
	seen := chatIssues.seen[id]
	chatIssues.seen[id] = true
	chatIssues.Unlock()
	if seen {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		text := "用法：`/issue 标题`，换行后写说明。Issue 建在连廊当前打开的项目里，负责人是你自己。"
		if title != "" {
			text = chatIssueText(p.fileIssue(ctx, title, body))
		}
		item := alcove.InboxItem{ID: "chat-issue-" + strings.ReplaceAll(id, "/", "-"), Kind: "message", Text: text, TS: time.Now().UTC().Format(time.RFC3339)}
		if err := post(ctx, item); err != nil && p.ah != nil {
			p.ah.Log("warn", "/issue reply: "+err.Error())
		}
	}()
}

// chatIssueResult is what cloister says it made.
type chatIssueResult struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Project  string `json:"project"`
	Assignee string `json:"assignee"`
	Kind     string `json:"kind"`
	Repo     string `json:"repo"`
}

func (p *plugin) fileIssue(ctx context.Context, title, body string) (chatIssueResult, error) {
	var out chatIssueResult
	if p.org == nil {
		return out, errNoOrg
	}
	raw, err := p.org.ChatIssue(ctx, title, body)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(raw, &out)
}

type chatIssueError string

func (e chatIssueError) Error() string { return string(e) }

const errNoOrg = chatIssueError("还没连上组织：连廊插件没在运行，或这台设备还没加入组织")

var kindLabels = map[string]string{"code": "代码", "answer": "答复", "file": "文件"}

// chatIssueText is the chat's line about an Issue made, or why none was.
func chatIssueText(r chatIssueResult, err error) string {
	if err != nil {
		msg := err.Error()
		if e, ok := err.(*jsonrpc.Error); ok {
			msg = e.Message
		}
		msg = strings.TrimPrefix(msg, "retry_later: ")
		return "没能在连廊新建 Issue：" + msg
	}
	kind := kindLabels[r.Kind]
	if kind == "" {
		kind = r.Kind
	}
	if r.Repo != "" {
		kind += "，仓库 " + r.Repo
	}
	assignee := r.Assignee
	if assignee == "" {
		assignee = "待分配"
	}
	return "已在连廊新建 Issue「" + r.Title + "」\n\n- 项目：" + r.Project + "\n- 负责人：" + assignee + "\n- 交付：" + kind
}
