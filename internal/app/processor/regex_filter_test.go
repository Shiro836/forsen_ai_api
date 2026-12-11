package processor

import (
	"log/slog"
	"testing"

	"app/db"
	"app/pkg/textfilter"

	"github.com/stretchr/testify/require"
)

func TestGlobalSwearsWhitelistStrict(t *testing.T) {
	s := &Service{logger: slog.Default()}
	settings := &db.UserSettings{}

	safe := []string{
		"good night",
		"NIGHT!",
		"a good night's sleep",
		"late-night stream",
		"long_night_of_solace",
		"what a nightmare",
		"the knight and his knights",
		"tonight at midnight",
		"negative attention",
		"stop neglecting the neighborhood",
		"friendly neighbour",
		"visited Nigeria and Montenegro",
		"eat a Snickers in Pochinki",
		"carried with negev and minigun",
		"zamknij się, pada śniegu, nigdy",
		"Königsberg",
		"same one game",
		"heavy machine guns",
		"mini-games",
	}
	for _, text := range safe {
		require.Empty(t, s.regexSpans(settings, text), "expected %q to be whitelisted", text)
	}

	filtered := []string{
		"mnight",
		"mknight",
		"knightmare",
		"night1",
		"1night",
		"n1ght",
		"ni-ght",
		"nig-ger",
		"night\u0301",
		"nightnigger",
		"bone game",
		"one gamer",
		"one  game",
		"gurney gurney",
		"knee grow",
		"ni ge",
		"kniga",
		"nigger",
		"nigga",
		"neger",
		"negro",
		"faggot",
		"chink",
		"kike",
		"goy",
		"grape",
	}
	for _, text := range filtered {
		require.NotEmpty(t, s.regexSpans(settings, text), "expected %q to stay filtered", text)
	}

	mixed := "good night mnight"
	got := textfilter.Censor(mixed, textfilter.Merge(s.regexSpans(settings, mixed)), "(filtered)")
	require.Equal(t, "good night m(filtered)ht", got)
}

func TestGlobalSwearsWhitelistDoesNotOverrideUserFilters(t *testing.T) {
	s := &Service{logger: slog.Default()}
	settings := &db.UserSettings{Filters: "night"}

	require.NotEmpty(t, s.regexSpans(settings, "good night"))
}
