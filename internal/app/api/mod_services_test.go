package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseSystemctlShow(t *testing.T) {
	sample := `Id=forsen_ai_api.service
ActiveState=active
SubState=running
ActiveEnterTimestamp=@1798201867
NRestarts=2
MemoryCurrent=149041152

Id=index-tts-cuda.service
ActiveState=inactive
SubState=dead
ActiveEnterTimestamp=n/a
NRestarts=0
MemoryCurrent=[not set]
`
	got := parseSystemctlShow(sample)
	require.Len(t, got, 2)

	app := got["forsen_ai_api.service"]
	assert.Equal(t, "active", app.ActiveState)
	assert.Equal(t, "running", app.SubState)
	assert.Equal(t, time.Unix(1798201867, 0), app.ActiveSince)
	assert.Equal(t, "2", app.Restarts)
	assert.True(t, app.HasMemory)
	assert.Equal(t, uint64(149041152), app.MemoryBytes)

	tts := got["index-tts-cuda.service"]
	assert.Equal(t, "inactive", tts.ActiveState)
	assert.False(t, tts.HasMemory)
	assert.True(t, tts.ActiveSince.IsZero())
}

func TestFormatUptimeAndMemory(t *testing.T) {
	now := time.Unix(1000000, 0)
	assert.Equal(t, "—", formatUptime(time.Time{}, now))
	assert.Equal(t, "45s", formatUptime(now.Add(-45*time.Second), now))
	assert.Equal(t, "12m 5s", formatUptime(now.Add(-(12*time.Minute+5*time.Second)), now))
	assert.Equal(t, "3h 20m", formatUptime(now.Add(-(3*time.Hour+20*time.Minute)), now))
	assert.Equal(t, "4d 13h", formatUptime(now.Add(-(4*24*time.Hour+13*time.Hour)), now))

	assert.Equal(t, "679 MiB", formatMemoryBytes(679*1024*1024))
	assert.Equal(t, "1.50 GiB", formatMemoryBytes(1536*1024*1024))
}

func TestFetchPrometheusAlerts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","data":{"alerts":[
			{"labels":{"alertname":"BAlert","severity":"warning"},"annotations":{"summary":"pending one"},"state":"pending"},
			{"labels":{"alertname":"AAlert","severity":"critical"},"annotations":{"summary":"firing one"},"state":"firing"},
			{"labels":{"alertname":"Ignored","severity":"warning"},"annotations":{"summary":"inactive"},"state":"inactive"}
		]}}`))
	}))
	defer srv.Close()

	alerts, errMsg := fetchPrometheusAlerts(context.Background(), srv.URL)
	assert.Empty(t, errMsg)
	require.Len(t, alerts, 2)
	assert.Equal(t, "AAlert", alerts[0].Name)
	assert.Equal(t, "firing", alerts[0].State)
	assert.Equal(t, "BAlert", alerts[1].Name)
	assert.Equal(t, "pending", alerts[1].State)
}

func TestModServiceRestartValidation(t *testing.T) {
	a := &API{}

	for _, tc := range []struct {
		id   string
		want int
	}{
		{id: "nonexistent", want: http.StatusNotFound},
		{id: "memory-embed", want: http.StatusForbidden},
	} {
		req := httptest.NewRequest(http.MethodPost, "/mod/services/"+tc.id+"/restart", nil)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", tc.id)
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

		rec := httptest.NewRecorder()
		a.modServiceRestart(rec, req)
		assert.Equal(t, tc.want, rec.Code, tc.id)
	}
}

func TestModServicesTemplateRenders(t *testing.T) {
	out := getString("mod-services", &modServicesPanel{
		Services: []modServiceRow{
			{ID: "llm", Label: "LLM", State: "active", SubState: "running", Uptime: "2d 4h", Memory: "55.55 GiB", Restarts: "0", Restartable: true},
			{ID: "memory-embed", Label: "Memory Embed", State: "failed", SubState: "failed", Uptime: "—", Memory: "—", Restarts: "3", Restartable: false},
		},
		Alerts: []modAlertRow{
			{Name: "TargetDown", Severity: "critical", State: "firing", Summary: "app is down"},
		},
	})
	assert.Contains(t, out, "/mod/services/llm/restart")
	assert.Contains(t, out, `hx-confirm="Restart LLM?`)
	assert.NotContains(t, out, "/mod/services/memory-embed/restart")
	assert.Contains(t, out, "/mod/services/stream")
	assert.NotContains(t, out, "every 10s")
	assert.NotContains(t, out, "Refresh")
	assert.Contains(t, out, "app is down")

	full := string(getHtml("mod.html", &modPage{Services: &modServicesPanel{}}))
	assert.NotContains(t, full, `hx-post="/restart"`)

	notice := getString("mod-services-notice", struct {
		Notice      string
		NoticeError bool
	}{Notice: "Restarted LLM"})
	assert.Contains(t, notice, "Restarted LLM")
}

func TestModServicesStreamSSE(t *testing.T) {
	a := &API{}
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/mod/services/stream", nil).WithContext(ctx)
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		a.modServicesStream(rec, req)
		close(done)
	}()

	time.Sleep(100 * time.Millisecond)
	cancel()
	<-done

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
	assert.Equal(t, "no", rec.Header().Get("X-Accel-Buffering"))
	assert.Contains(t, rec.Body.String(), "event: state\ndata: ")
}
