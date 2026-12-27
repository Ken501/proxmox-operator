package proxmox

import (
	"encoding/json"
	"testing"
)

func TestResourceNumbers(t *testing.T) {
	for in, want := range map[string]Float{`{"cpu":0.25}`: 0.25, `{"cpu":"0.25"}`: 0.25, `{"cpu":0}`: 0, `{"cpu":null}`: 0, `{"cpu":""}`: 0, `{}`: 0, `{"cpu":1.5e-05}`: 1.5e-05} {
		var r Resource
		if err := json.Unmarshal([]byte(in), &r); err != nil || r.CPU != want {
			t.Errorf("%s: %v, %v; want %v", in, r.CPU, err, want)
		}
	}
	if err := json.Unmarshal([]byte(`{"cpu":"much"}`), &Resource{}); err == nil {
		t.Error("text accepted as a number")
	}
}
