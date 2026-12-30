package ansible

import (
	"net/url"
	"strings"
)

// agentRegistries is the content of registries.yaml, and the certificates it names.
func agentRegistries(a Agent, mirrors []Mirror) (registries map[string]any, certificates []map[string]string) {
	hosts, configs := map[string]any{}, map[string]any{}
	certificates = []map[string]string{}
	for _, m := range mirrors {
		hosts[m.Registry] = map[string]any{"endpoint": []string{strings.TrimRight(m.URL, "/")}}
		if m.CA == "" {
			continue
		}
		u, err := url.Parse(m.URL)
		if err != nil {
			continue // the API only takes valid ones
		}
		path := "/etc/rancher/" + string(a) + "/mirrors/" + strings.ReplaceAll(u.Host, ":", "_") + ".crt"
		configs[u.Host] = map[string]any{"tls": map[string]string{"ca_file": path}}
		certificates = append(certificates, map[string]string{"path": path, "ca": m.CA})
	}
	return map[string]any{"mirrors": hosts, "configs": configs}, certificates
}

func agentVariables(j Join) map[string]any {
	taints := j.Agent.Taints
	if taints == nil {
		taints = []string{}
	}
	config := map[string]any{"server": j.Agent.ServerURL, "token": j.Agent.Token, "node-taint": taints}
	if j.PauseImage != "" {
		config["pause-image"] = j.PauseImage
	}
	registries, certificates := agentRegistries(j.Agent.Agent, j.Mirrors)
	return map[string]any{
		"pvekit_agent":              j.Agent.Agent,
		"pvekit_agent_version":      j.Agent.Version,
		"pvekit_agent_url":          j.Agent.DownloadURL + "/v" + strings.ReplaceAll(j.Agent.Version, "+", "%2B"),
		"pvekit_agent_config":       config,
		"pvekit_agent_registries":   registries,
		"pvekit_agent_certificates": certificates,
		"pvekit_proxy":              j.ProxyURL,
		"pvekit_no_proxy":           strings.Join(j.NoProxy, ","),
		"pvekit_node_labels":        j.Labels,
	}
}
