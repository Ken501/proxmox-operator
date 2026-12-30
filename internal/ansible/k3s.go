package ansible

import (
	"net/url"
	"strings"
)

// k3sMirrorsDir has the certificates of mirrors.
const k3sMirrorsDir = "/etc/rancher/k3s/mirrors/"

// k3sRegistries is the content of k3s' registries.yaml, and the certificates it names.
func k3sRegistries(mirrors []Mirror) (registries map[string]any, certificates []map[string]string) {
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
		path := k3sMirrorsDir + strings.ReplaceAll(u.Host, ":", "_") + ".crt"
		configs[u.Host] = map[string]any{"tls": map[string]string{"ca_file": path}}
		certificates = append(certificates, map[string]string{"path": path, "ca": m.CA})
	}
	return map[string]any{"mirrors": hosts, "configs": configs}, certificates
}

func k3sVariables(j Join) map[string]any {
	taints := j.K3s.Taints
	if taints == nil {
		taints = []string{}
	}
	config := map[string]any{"server": j.K3s.ServerURL, "token": j.K3s.Token, "node-taint": taints}
	if j.PauseImage != "" {
		config["pause-image"] = j.PauseImage
	}
	registries, certificates := k3sRegistries(j.Mirrors)
	return map[string]any{
		"pvekit_k3s_version":      j.K3s.Version,
		"pvekit_k3s_url":          j.K3s.DownloadURL + "/v" + strings.ReplaceAll(j.K3s.Version, "+", "%2B"),
		"pvekit_k3s_config":       config,
		"pvekit_k3s_registries":   registries,
		"pvekit_k3s_certificates": certificates,
		"pvekit_proxy":            j.ProxyURL,
		"pvekit_no_proxy":         strings.Join(j.NoProxy, ","),
		"pvekit_node_labels":      j.Labels,
	}
}
