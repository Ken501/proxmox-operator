package ansible

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAgentRegistries(t *testing.T) {
	registries, certificates := agentRegistries(K3s, []Mirror{
		{Registry: "docker.io", URL: "https://mirror.example.com/v2/hub/"},
		{Registry: "*", URL: "https://all.example.com:5000", CA: "a certificate"},
	})
	b, _ := json.Marshal(registries)
	want := `{"configs":{"all.example.com:5000":{"tls":{"ca_file":"/etc/rancher/k3s/mirrors/all.example.com_5000.crt"}}},` +
		`"mirrors":{"*":{"endpoint":["https://all.example.com:5000"]},"docker.io":{"endpoint":["https://mirror.example.com/v2/hub"]}}}`
	if string(b) != want {
		t.Errorf("registries = %s\nwant %s", b, want)
	}
	if len(certificates) != 1 || certificates[0]["ca"] != "a certificate" {
		t.Errorf("certificates = %v", certificates)
	}
}

func TestAgentFiles(t *testing.T) {
	run := Run{Hosts: []Host{{Name: "a", Address: "192.0.2.1"}}, User: "ops", Join: &Join{Agent: &AgentJoin{Agent: K3s, ServerURL: "https://k3s.example.com", Token: "t", Version: "1.36.8+k3s1", DownloadURL: "https://example.com"}}}
	files, err := Files(run)
	if err != nil {
		t.Fatal(err)
	}
	if files["agent.yaml"] == nil || files["modules.yaml"] == nil || files["join.yaml"] != nil || !strings.Contains(string(files["join.json"]), `"node-taint":[]`) {
		t.Errorf("join.json = %s", files["join.json"])
	}
	// Someone who may only write VMNodePools must not run templates in the Job
	run.Join.Agent.Taints = []string{"{{ 7 }}=:NoSchedule"}
	if _, err := Files(run); err == nil {
		t.Error("a template in a taint was accepted")
	}
}
