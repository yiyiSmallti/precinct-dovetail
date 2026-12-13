package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCloudPresets(t *testing.T) {
	c := &Core{cfg: Config{DataDir: t.TempDir()}}
	fields := map[string]any{"env_name": "开发", "env_cpu": "10", "env_memory": "16", "local_runtime": "index", "local_model": "demo/model", "local_effort": "high"}
	if c.changeEnvironment("env_save", fields) == nil {
		t.Fatal("unapproved")
	}
	c.st.DeviceState = "approved"
	if err := c.changeEnvironment("env_save", fields); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(c.cfg.DataDir, StateFile))
	if err != nil {
		t.Fatal(err)
	}
	var state State
	if err := json.Unmarshal(data, &state); err != nil || state.CloudSizes["开发"] != (CloudSize{10, 16}) {
		t.Fatal(err, state.CloudSizes)
	}
	fields["env_cpu"] = "11"
	if c.changeEnvironment("env_save", fields) == nil {
		t.Fatal("oversize")
	}
	fields["env_cpu"] = "2"
	if err := c.changeEnvironment("env_save", fields); err != nil {
		t.Fatal(err)
	}
	env, err := c.cloudSelection("custom:开发", fields)
	if err != nil || env.CPU != 2 || env.MemoryGiB != 16 || env.Model != "demo/model" || env.Effort != "high" {
		t.Fatal(env, err)
	}
	if err := c.changeEnvironment("env_remove:开发", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.cloudSelection("custom:开发", fields); err == nil {
		t.Fatal("deleted")
	}
	env, err = c.cloudSelection("standard", fields)
	if err != nil || env.CPU != 1 || env.MemoryGiB != 2 {
		t.Fatal(err, env)
	}
}

func TestCloudManagedCodex(t *testing.T) {
	c := &Core{}
	values := map[string]any{"local_runtime": "codex", "local_model": "opencode-go/deepseek-v4.1-flash", "local_effort": "high"}
	env, err := c.cloudSelection("standard", values)
	if err != nil || env.Runtime != "codex" || env.Model != values["local_model"] || env.Effort != "high" {
		t.Fatal(env, err)
	}
	values["local_runtime"] = "codex-native"
	if _, err := c.cloudSelection("standard", values); err == nil {
		t.Fatal("personal login cannot run in the cloud")
	}
}

func TestCloudDeviceSelection(t *testing.T) {
	c := &Core{}
	v := map[string]any{"model_source": "device", "local_runtime": "codex", "selected_model": "user/model", "local_effort": "high"}
	if _, err := c.cloudSelection("standard", v); err == nil {
		t.Fatal("missing channel")
	}
	v["device_channel"] = strings.Repeat("a", 64)
	env, err := c.cloudSelection("standard", v)
	if err != nil || env.ModelSource != "device" || env.Model != "user/model" || env.Effort != "high" || env.Runtime != "codex" {
		t.Fatal(env, err)
	}
	v["model_source"] = "organization"
	if _, err = c.cloudSelection("standard", v); err == nil {
		t.Fatal("leaked channel")
	}
}
