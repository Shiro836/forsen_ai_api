package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

type managedService struct {
	ID          string
	Label       string
	Unit        string
	UserUnit    bool
	Restartable bool
	Self        bool
}

var managedServices = []managedService{
	{ID: "app", Label: "App", Unit: "forsen_ai_api.service", Restartable: true, Self: true},
	{ID: "ingest", Label: "Twitch Ingest", Unit: "forsen_ai_ingest.service", Restartable: true},
	{ID: "clanker", Label: "Clanker", Unit: "forsen_ai_clanker.service", Restartable: true},
	{ID: "emote-service", Label: "Emote Service", Unit: "emote-service.service", Restartable: true},
	{ID: "index-tts", Label: "IndexTTS", Unit: "index-tts-cuda.service", Restartable: true},
	{ID: "style", Label: "StyleTTS", Unit: "style.service", Restartable: true},
	{ID: "llm", Label: "LLM", Unit: "llm_text3.service", Restartable: true},
	{ID: "singing", Label: "Singing", Unit: "singing.service", UserUnit: true, Restartable: true},
	{ID: "memory-embed", Label: "Memory Embed", Unit: "memory-embed.service"},
	{ID: "infinity-emote", Label: "Emote Embed", Unit: "infinity-emote.service"},
}

const prometheusAlertsURL = "http://127.0.0.1:9091/api/v1/alerts"

type modServiceRow struct {
	ID          string
	Label       string
	State       string
	SubState    string
	Uptime      string
	Memory      string
	Restarts    string
	Restartable bool
}

type modAlertRow struct {
	Name     string
	Severity string
	State    string
	Summary  string
}

type modServicesPanel struct {
	Services    []modServiceRow
	Alerts      []modAlertRow
	AlertsError string
	Notice      string
	NoticeError bool
}

type unitProps struct {
	ActiveState string
	SubState    string
	ActiveSince time.Time
	MemoryBytes uint64
	HasMemory   bool
	Restarts    string
}

func findManagedService(id string) (managedService, bool) {
	for _, svc := range managedServices {
		if svc.ID == id {
			return svc, true
		}
	}
	return managedService{}, false
}

func userSystemdEnv() []string {
	uid := strconv.Itoa(os.Getuid())
	runDir := "/run/user/" + uid
	return append(os.Environ(),
		"XDG_RUNTIME_DIR="+runDir,
		"DBUS_SESSION_BUS_ADDRESS=unix:path="+runDir+"/bus",
	)
}

func parseSystemctlShow(out string) map[string]unitProps {
	res := make(map[string]unitProps)
	for _, block := range strings.Split(strings.TrimSpace(out), "\n\n") {
		var id string
		var p unitProps
		for _, line := range strings.Split(block, "\n") {
			k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
			if !ok {
				continue
			}
			switch k {
			case "Id":
				id = v
			case "ActiveState":
				p.ActiveState = v
			case "SubState":
				p.SubState = v
			case "ActiveEnterTimestamp":
				if sec, ok := strings.CutPrefix(v, "@"); ok {
					if ts, err := strconv.ParseInt(sec, 10, 64); err == nil && ts > 0 {
						p.ActiveSince = time.Unix(ts, 0)
					}
				}
			case "MemoryCurrent":
				if bytes, err := strconv.ParseUint(v, 10, 64); err == nil && bytes < ^uint64(0) {
					p.MemoryBytes = bytes
					p.HasMemory = true
				}
			case "NRestarts":
				p.Restarts = v
			}
		}
		if id != "" {
			res[id] = p
		}
	}
	return res
}

func formatUptime(since, now time.Time) string {
	if since.IsZero() || now.Before(since) {
		return "—"
	}
	d := now.Sub(since)
	days := int(d / (24 * time.Hour))
	hours := int((d % (24 * time.Hour)) / time.Hour)
	mins := int((d % time.Hour) / time.Minute)
	secs := int((d % time.Minute) / time.Second)
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, mins)
	case mins > 0:
		return fmt.Sprintf("%dm %ds", mins, secs)
	default:
		return fmt.Sprintf("%ds", secs)
	}
}

func formatMemoryBytes(b uint64) string {
	const (
		mib = 1024 * 1024
		gib = 1024 * mib
	)
	if b >= gib {
		return fmt.Sprintf("%.2f GiB", float64(b)/float64(gib))
	}
	return fmt.Sprintf("%.0f MiB", float64(b)/float64(mib))
}

func querySystemdUnits(ctx context.Context, user bool, units []string) map[string]unitProps {
	if len(units) == 0 {
		return nil
	}
	qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	args := []string{"show", "--timestamp=unix", "--no-pager", "--property=Id,ActiveState,SubState,ActiveEnterTimestamp,MemoryCurrent,NRestarts"}
	if user {
		args = append([]string{"--user"}, args...)
	}
	args = append(args, units...)

	cmd := exec.CommandContext(qctx, "systemctl", args...)
	if user {
		cmd.Env = userSystemdEnv()
	}
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return parseSystemctlShow(string(out))
}

func fetchPrometheusAlerts(ctx context.Context, endpoint string) ([]modAlertRow, string) {
	qctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()

	req, err := http.NewRequestWithContext(qctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "alerts unavailable"
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "alerts unavailable"
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Sprintf("alerts status %d", resp.StatusCode)
	}

	var payload struct {
		Status string `json:"status"`
		Data   struct {
			Alerts []struct {
				Labels      map[string]string `json:"labels"`
				Annotations map[string]string `json:"annotations"`
				State       string            `json:"state"`
			} `json:"alerts"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, "alerts parse error"
	}

	alerts := make([]modAlertRow, 0, len(payload.Data.Alerts))
	for _, a := range payload.Data.Alerts {
		if a.State != "firing" && a.State != "pending" {
			continue
		}
		summary := a.Annotations["summary"]
		if summary == "" {
			summary = a.Labels["alertname"]
		}
		alerts = append(alerts, modAlertRow{
			Name:     a.Labels["alertname"],
			Severity: a.Labels["severity"],
			State:    a.State,
			Summary:  summary,
		})
	}
	slices.SortFunc(alerts, func(a, b modAlertRow) int {
		if a.State != b.State {
			if a.State == "firing" {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return alerts, ""
}

func (api *API) buildModServicesPanel(ctx context.Context, notice string, noticeErr bool) *modServicesPanel {
	var sysUnits, userUnits []string
	for _, svc := range managedServices {
		if svc.UserUnit {
			userUnits = append(userUnits, svc.Unit)
		} else {
			sysUnits = append(sysUnits, svc.Unit)
		}
	}

	sysProps := querySystemdUnits(ctx, false, sysUnits)
	userProps := querySystemdUnits(ctx, true, userUnits)
	now := time.Now()

	rows := make([]modServiceRow, 0, len(managedServices))
	for _, svc := range managedServices {
		var p unitProps
		var ok bool
		if svc.UserUnit {
			p, ok = userProps[svc.Unit]
		} else {
			p, ok = sysProps[svc.Unit]
		}
		row := modServiceRow{
			ID:          svc.ID,
			Label:       svc.Label,
			State:       "unknown",
			Uptime:      "—",
			Memory:      "—",
			Restarts:    "—",
			Restartable: svc.Restartable,
		}
		if ok {
			if p.ActiveState != "" {
				row.State = p.ActiveState
			}
			row.SubState = p.SubState
			if p.ActiveState == "active" {
				row.Uptime = formatUptime(p.ActiveSince, now)
			}
			if p.HasMemory {
				row.Memory = formatMemoryBytes(p.MemoryBytes)
			}
			if p.Restarts != "" {
				row.Restarts = p.Restarts
			}
		}
		rows = append(rows, row)
	}

	alerts, alertsErr := fetchPrometheusAlerts(ctx, prometheusAlertsURL)

	return &modServicesPanel{
		Services:    rows,
		Alerts:      alerts,
		AlertsError: alertsErr,
		Notice:      notice,
		NoticeError: noticeErr,
	}
}

func (api *API) modServices(w http.ResponseWriter, r *http.Request) {
	panel := api.buildModServicesPanel(r.Context(), "", false)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = html.ExecuteTemplate(w, "mod-services", panel)
}

func (api *API) modServiceRestart(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	svc, ok := findManagedService(id)
	if !ok {
		http.Error(w, "unknown service", http.StatusNotFound)
		return
	}
	if !svc.Restartable {
		http.Error(w, "service cannot be restarted here", http.StatusForbidden)
		return
	}

	if svc.Self {
		api.logger.Info("mod restarting self service", "unit", svc.Unit)
		time.AfterFunc(300*time.Millisecond, func() {
			cmd := exec.Command("sudo", "-n", "/usr/bin/systemctl", "restart", svc.Unit)
			if out, err := cmd.CombinedOutput(); err != nil {
				api.logger.Error("self restart via systemctl failed, falling back to exit", "err", err, "out", string(out))
				os.Exit(0)
			}
		})
		panel := api.buildModServicesPanel(r.Context(), "Restarting "+svc.Label+"...", false)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = html.ExecuteTemplate(w, "mod-services", panel)
		return
	}

	cctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	var cmd *exec.Cmd
	if svc.UserUnit {
		cmd = exec.CommandContext(cctx, "systemctl", "--user", "restart", svc.Unit)
		cmd.Env = userSystemdEnv()
	} else {
		cmd = exec.CommandContext(cctx, "sudo", "-n", "/usr/bin/systemctl", "restart", svc.Unit)
	}

	var notice string
	var noticeErr bool
	if out, err := cmd.CombinedOutput(); err != nil {
		api.logger.Error("mod service restart failed", "unit", svc.Unit, "err", err, "out", strings.TrimSpace(string(out)))
		notice = fmt.Sprintf("Failed to restart %s: %v", svc.Label, err)
		noticeErr = true
	} else {
		api.logger.Info("mod restarted service", "unit", svc.Unit)
		notice = "Restarted " + svc.Label
	}

	panel := api.buildModServicesPanel(r.Context(), notice, noticeErr)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = html.ExecuteTemplate(w, "mod-services", panel)
}
