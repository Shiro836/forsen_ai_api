package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
)

func TestValidTwitchLogin(t *testing.T) {
	for _, valid := range []string{"forsen", "shirogopher", "djfors_", "User_123"} {
		assert.True(t, validTwitchLogin(valid), valid)
	}
	for _, invalid := range []string{"", ".env", "config.json", "robots.txt", "docker-compose.yml", "wp-login.php", "foo-bar", "a/b"} {
		assert.False(t, validTwitchLogin(invalid), invalid)
	}
}

func TestObsOverlayRejectsInvalidLoginWithoutDB(t *testing.T) {
	a := &API{} // nil db: any DB call would panic
	for _, login := range []string{".env", "config.json", "robots.txt", "docker-compose.yml"} {
		req := httptest.NewRequest(http.MethodGet, "/"+login, nil)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("twitch_login", login)
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

		rec := httptest.NewRecorder()
		a.obsOverlay(rec, req)
		assert.Equal(t, http.StatusNotFound, rec.Code, login)
	}
}
