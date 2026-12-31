package ansible

import (
	"io/fs"
	"regexp"
	"testing"

	"sigs.k8s.io/yaml"
)

// packageCommand matches the commands that get something from a package source.
var packageCommand = regexp.MustCompile(`\b(dnf|zypper)\b.*\b(repoquery|install|refresh)\b|\bapt-get\b|\bcurl\b`)

// TestNetworkTasksRepeat checks that a short network outage doesn't fail a run: every task
// that downloads something is repeated.
func TestNetworkTasksRepeat(t *testing.T) {
	names, err := fs.Glob(files, "files/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, name := range names {
		data, err := files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		var tasks []map[string]any
		if err := yaml.Unmarshal(data, &tasks); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		eachTask(tasks, func(task map[string]any) {
			if !needsNetwork(task) {
				return
			}
			found++
			register, _ := task["register"].(string)
			if register == "" || task["until"] != register+" is success" || task["retries"] == nil || task["delay"] == nil {
				t.Errorf("%s: task %q needs the network, but isn't repeated when it fails", name, task["name"])
			}
		})
	}
	if found < 15 {
		t.Errorf("found %d tasks that need the network, want at least 15: does this test still recognize them?", found)
	}
}

// eachTask calls do for the tasks of plays and blocks, at any depth.
func eachTask(tasks []map[string]any, do func(map[string]any)) {
	for _, task := range tasks {
		do(task)
		for _, key := range []string{"pre_tasks", "tasks", "post_tasks", "handlers", "block", "rescue", "always"} {
			var inner []map[string]any
			list, _ := task[key].([]any)
			for _, item := range list {
				if m, ok := item.(map[string]any); ok {
					inner = append(inner, m)
				}
			}
			eachTask(inner, do)
		}
	}
}

func needsNetwork(task map[string]any) bool {
	for _, module := range []string{"get_url", "uri", "apt", "dnf", "package", "rpm_key"} {
		if task["ansible.builtin."+module] != nil {
			return true
		}
	}
	for _, module := range []string{"command", "shell"} {
		command, err := yaml.Marshal(task["ansible.builtin."+module])
		if err == nil && packageCommand.Match(regexp.MustCompile(`\s+`).ReplaceAll(command, []byte(" "))) {
			return true
		}
	}
	return false
}
