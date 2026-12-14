package metrics

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

func TestRegisterDBPoolExposesTheReadings(t *testing.T) {
	reg := prometheus.NewRegistry()
	RegisterDBPool(reg, func() DBPoolStats {
		return DBPoolStats{Acquired: 4, Idle: 1, Max: 5, Acquires: 90, EmptyAcquires: 7, AcquireWait: 1500 * time.Millisecond}
	})
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, f := range families {
		m := f.GetMetric()[0]
		switch {
		case m.GetGauge() != nil:
			got[f.GetName()] = m.GetGauge().GetValue()
		case m.GetCounter() != nil:
			got[f.GetName()] = m.GetCounter().GetValue()
		}
	}
	want := map[string]float64{
		"db_pool_connections_acquired":       4,
		"db_pool_connections_idle":           1,
		"db_pool_connections_max":            5,
		"db_pool_acquires_total":             90,
		"db_pool_empty_acquires_total":       7,
		"db_pool_acquire_wait_seconds_total": 1.5,
	}
	for name, v := range want {
		if got[name] != v {
			t.Fatalf("%s = %v, want %v (all: %v)", name, got[name], v, got)
		}
	}
}
