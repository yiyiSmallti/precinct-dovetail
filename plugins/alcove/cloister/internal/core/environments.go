package core

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

const maxCPU, maxGiB = 10, 16

type CloudSize struct {
	CPU       int `json:"cpu"`
	MemoryGiB int `json:"memory_gib"`
}

func sizes(n int, suffix string) []map[string]string {
	var out []map[string]string
	for i := 1; i <= n; i++ {
		out = append(out, map[string]string{"value": strconv.Itoa(i), "label": strconv.Itoa(i) + suffix})
	}
	return out
}

// Persist only resource presets. Resolve the model, runtime and effort again for every launch.
func (c *Core) environmentSection() map[string]any {
	fields := []map[string]any{
		{"id": "env_name", "type": "text", "label": "环境名称", "placeholder": "例如 日常开发"},
		{"id": "env_cpu", "type": "select", "label": "CPU", "options": sizes(maxCPU, " 核"), "value": "2"},
		{"id": "env_memory", "type": "select", "label": "内存", "options": sizes(maxGiB, " GiB"), "value": "4"},
		{"id": "env_save", "type": "button", "label": "保存云环境", "help": "同名保存会更新配置，仅影响下次派发。"},
	}
	for _, name := range c.environmentNames() {
		s := c.st.CloudSizes[name]
		fields = append(fields, map[string]any{"type": "button", "id": "env_remove:" + name, "label": fmt.Sprintf("删除「%s」 · %d 核 %d GiB", name, s.CPU, s.MemoryGiB)})
	}
	return map[string]any{"title": "我的云环境", "collapsible": true, "description": "每个云环境最多 10 核、16 GiB。可创建多个环境并同时运行。跟随工作区的运行时、模型和思考强度。个人模型由发起设备请求，请保持 Alcove 在线。", "fields": fields}
}

func (c *Core) environmentNames() []string {
	names := make([]string, 0, len(c.st.CloudSizes))
	for name := range c.st.CloudSizes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (c *Core) environmentField(id string) map[string]any {
	options := []map[string]string{{"value": "standard", "label": "标准 · 1 核 2 GiB"}, {"value": "large", "label": "大 · 4 核 8 GiB"}}
	for _, name := range c.environmentNames() {
		s := c.st.CloudSizes[name]
		options = append(options, map[string]string{"value": "custom:" + name, "label": fmt.Sprintf("%s · %d 核 %d GiB", name, s.CPU, s.MemoryGiB)})
	}
	return map[string]any{"id": "tier:" + id, "type": "select", "label": "云环境", "value": "standard", "options": options}
}

func (c *Core) changeEnvironment(action string, values map[string]any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.st.DeviceState != "approved" {
		return errors.New("请先加入组织并完成设备审批")
	}
	next := map[string]CloudSize{}
	for k, v := range c.st.CloudSizes {
		next[k] = v
	}
	if action == "env_save" {
		name, _ := values["env_name"].(string)
		name = strings.TrimSpace(name)
		if name == "" || utf8.RuneCountInString(name) > 48 || strings.ContainsAny(name, "\r\n\t") {
			return errors.New("请填写 1 至 48 个字符的环境名称")
		}
		cpu, _ := strconv.Atoi(fmt.Sprint(values["env_cpu"]))
		mem, _ := strconv.Atoi(fmt.Sprint(values["env_memory"]))
		if cpu < 1 || cpu > maxCPU || mem < 1 || mem > maxGiB {
			return errors.New("每个云环境可选 1 至 10 核 CPU、1 至 16 GiB 内存")
		}
		next[name] = CloudSize{cpu, mem}
	} else {
		delete(next, strings.TrimPrefix(action, "env_remove:"))
	}
	old := c.st.CloudSizes
	c.st.CloudSizes = next
	if err := c.save(); err != nil {
		c.st.CloudSizes = old
		return err
	}
	return nil
}

func (c *Core) cloudSelection(tier string, values map[string]any) (*cloister.CloudEnvironment, error) {
	runtime, present := values["local_runtime"].(string)
	if !present && !strings.HasPrefix(tier, "custom:") {
		return nil, nil
	} // pre-selection clients
	if runtime != "index" && runtime != "dsh" && runtime != "codex" {
		return nil, errors.New("当前云端支持 Index、Codex 和 DSH，请切换本地运行时或更新 Alcove")
	}
	model, _ := values["local_model"].(string)
	source, _ := values["model_source"].(string)
	channel, _ := values["device_channel"].(string)
	if source != "" {
		model, _ = values["selected_model"].(string)
		if source != "organization" && source != "device" || (source == "device") != (channel != "") || channel != "" && len(channel) != 64 {
			return nil, errors.New("请重新选择模型来源")
		}
	}
	effort, _ := values["local_effort"].(string)
	if model == "" {
		return nil, errors.New("请先在 Alcove 选择本地模型")
	}
	name, size := "标准", CloudSize{1, 2}
	if tier == "large" {
		name, size = "大", CloudSize{4, 8}
	} else if strings.HasPrefix(tier, "custom:") {
		name = strings.TrimPrefix(tier, "custom:")
		c.mu.Lock()
		selected, ok := c.st.CloudSizes[name]
		c.mu.Unlock()
		if !ok {
			return nil, errors.New("该云环境已删除，请重新选择")
		}
		size = selected
	} else if tier != "" && tier != "standard" {
		return nil, errors.New("请选择有效云环境")
	}
	return &cloister.CloudEnvironment{ModelSource: source, DeviceChannel: channel, Name: name, CPU: size.CPU, MemoryGiB: size.MemoryGiB, Runtime: runtime, Model: model, Effort: effort}, nil
}
