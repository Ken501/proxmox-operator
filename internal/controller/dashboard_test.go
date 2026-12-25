package controller

import (
	"os"
	"regexp"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// The dashboard and the alerts only use metrics that exist.
func TestDashboardMetrics(t *testing.T) {
	known := map[string]bool{"proxmox_operator_build_info": true}
	descs := make(chan *prometheus.Desc, 100)
	for _, c := range []prometheus.Collector{vmReadySeconds, vmCreateFailures, hostRuns, proxmoxRequests, &resourceCollector{}} {
		c.Describe(descs)
	}
	close(descs)
	name := regexp.MustCompile(`fqName: "([^"]+)"`)
	for d := range descs {
		known[name.FindStringSubmatch(d.String())[1]] = true
	}
	suffix := regexp.MustCompile(`_(bucket|sum|count)$`)
	for _, file := range []string{"dashboards/proxmox-operator.json", "templates/metrics.yaml"} {
		b, err := os.ReadFile("../../charts/proxmox-operator/" + file)
		if err != nil {
			t.Fatal(err)
		}
		used := regexp.MustCompile(`proxmox_operator_\w+`).FindAllString(string(b), -1)
		if len(used) == 0 {
			t.Errorf("%s uses no metrics", file)
		}
		for _, m := range used {
			if !known[m] && !known[suffix.ReplaceAllString(m, "")] {
				t.Errorf("%s uses %s, which doesn't exist", file, m)
			}
		}
	}
}
