package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"go.uber.org/zap/zapcore"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

func TestLogLevels(t *testing.T) {
	var out bytes.Buffer
	log := zap.New(zap.WriteTo(&out), zap.Level(zapcore.Level(-2)), func(o *zap.Options) {
		o.EncoderConfigOptions = append(o.EncoderConfigOptions, func(c *zapcore.EncoderConfig) { c.EncodeLevel = encodeLevel })
	})
	for v, want := range []string{"info", "debug", "trace"} {
		out.Reset()
		log.V(v).Info("x")
		var line struct{ Level string }
		if err := json.Unmarshal(out.Bytes(), &line); err != nil || line.Level != want {
			t.Errorf("V(%d) = %s (%v), want level %q", v, out.String(), err, want)
		}
	}
}
