package metric

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGetDockerMetricsFromDaemon(t *testing.T) {
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.44")
		w.Header().Set("Content-Type", "application/json")
		body := "{}"
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			if r.URL.Query().Get("all") != "1" {
				t.Errorf("expected all containers, got query %q", r.URL.RawQuery)
			}
			body = `[{"Id":"abc","Names":["/web"],"Image":"nginx"}]`
		case strings.HasSuffix(r.URL.Path, "/containers/abc/json"):
			body = `{"Id":"abc","State":{"Status":"running","Running":true,"StartedAt":"2026-01-01T00:00:00Z",
				"Health":{"Status":"healthy"}},"Config":{"ExposedPorts":{"80/tcp":{}}}}`
		case strings.HasSuffix(r.URL.Path, "/containers/abc/stats"):
			if q := r.URL.Query(); q.Get("stream") != "false" || q.Has("one-shot") {
				t.Errorf("CPU usage needs a previous sample, got query %q", r.URL.RawQuery)
			}
			body = `{"cpu_stats":{"cpu_usage":{"total_usage":200},"system_cpu_usage":2000,"online_cpus":2},
				"precpu_stats":{"cpu_usage":{"total_usage":100},"system_cpu_usage":1000}}`
		}
		_, _ = w.Write([]byte(body))
	}))
	defer daemon.Close()
	t.Setenv("DOCKER_HOST", "tcp://"+daemon.Listener.Addr().String())
	t.Setenv("DOCKER_API_VERSION", "")
	t.Setenv("DOCKER_CERT_PATH", "")

	metrics, errs := GetDockerMetrics(true)
	if len(errs) != 0 || len(metrics) != 1 {
		t.Fatalf("expected one container, got %+v, %+v", metrics, errs)
	}
	got, ok := metrics[0].(ContainerMetrics)
	if !ok {
		t.Fatalf("unexpected metric type %T", metrics[0])
	}
	if got.ContainerName != "web" || got.Status != "running" || !got.Running || got.StartedAt != 1767225600 ||
		got.Health == nil || !got.Health.Healthy || got.Health.Source != SourceContainerHealthCheck {
		t.Errorf("unexpected container state: %+v", got)
	}
	if len(got.ExposedPorts) != 1 || got.ExposedPorts[0] != (Port{Port: "80", Protocol: "tcp"}) {
		t.Errorf("unexpected ports: %+v", got.ExposedPorts)
	}
	if got.Stats == nil || got.Stats.CPUPercent != 20 {
		t.Errorf("unexpected stats: %+v", got.Stats)
	}
}
