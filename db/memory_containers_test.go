//go:build integration

package db

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestContainersMemory(t *testing.T) {
	ctx := context.Background()
	database := startPostgres(t)
	if err := database.ApplyMigrations(ctx, Migrations, MigrationsDir, nil); err != nil {
		t.Fatalf("migrations: %v", err)
	}
	if err := database.ApplyMigrations(ctx, Migrations, MigrationsDir, nil); err != nil {
		t.Fatalf("re-apply migrations: %v", err)
	}

	insertUser := func(login string, twitchID int, settings UserSettings) uuid.UUID {
		t.Helper()
		raw, err := json.Marshal(settings)
		if err != nil {
			t.Fatal(err)
		}
		var id uuid.UUID
		if err := database.QueryRow(ctx, `
			INSERT INTO users (twitch_login, twitch_user_id, twitch_refresh_token, twitch_access_token, data)
			VALUES ($1, $2, 'r', 'a', $3) RETURNING id
		`, login, twitchID, raw).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	insertCard := func(owner uuid.UUID, name string) uuid.UUID {
		t.Helper()
		var id uuid.UUID
		if err := database.QueryRow(ctx, `
			INSERT INTO char_cards (owner_user_id, name, description, public)
			VALUES ($1, $2, 'desc', true) RETURNING id
		`, owner, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	chA := insertUser("streamer_a", 101, UserSettings{CrossStreamerMemory: true})
	chB := insertUser("streamer_b", 102, UserSettings{CrossStreamerMemory: true})
	chC := insertUser("streamer_c", 103, UserSettings{})

	settingsC, err := database.GetUserSettings(ctx, chC)
	if err != nil {
		t.Fatal(err)
	}
	if !settingsC.MemoryEnabled() || settingsC.CrossCharMemory || settingsC.CrossStreamerMemory {
		t.Fatalf("unexpected default settings: %+v", settingsC)
	}

	card1 := insertCard(chA, "Forsen")
	card2 := insertCard(chA, "Okayeg")

	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	epA1, err := database.InsertMemoryEpisode(ctx, &MemoryEpisode{
		ChannelID:       chA,
		CardID:          &card1,
		CardName:        "Forsen",
		ViewerTwitchID:  5001,
		ViewerLogin:     "baj_one",
		Handler:         "ai",
		UserMsg:         "raw hello",
		AIReply:         "raw reply",
		FilteredUserMsg: "filtered hello",
		FilteredAIReply: "filtered reply",
		Embedding:       []float32{0.25, 0.5, -0.75},
		CreatedAt:       base.Add(1 * time.Minute),
	})
	if err != nil {
		t.Fatalf("insert epA1: %v", err)
	}

	epA2, err := database.InsertMemoryEpisode(ctx, &MemoryEpisode{
		ChannelID:       chA,
		CardID:          &card2,
		CardName:        "Okayeg",
		ViewerTwitchID:  5002,
		ViewerLogin:     "eg_enjoyer",
		Handler:         "ai",
		UserMsg:         "gib eg",
		AIReply:         "respekte smol insekte",
		FilteredUserMsg: "gib eg",
		FilteredAIReply: "respekte smol insekte",
		Importance:      2.5,
		CreatedAt:       base.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("insert epA2: %v", err)
	}

	epB1, err := database.InsertMemoryEpisode(ctx, &MemoryEpisode{
		ChannelID:       chB,
		CardID:          &card1,
		CardName:        "Forsen",
		ViewerTwitchID:  6001,
		ViewerLogin:     "viewer_b",
		Handler:         "ai",
		UserMsg:         "opted in cross streamer",
		AIReply:         "shared lore",
		FilteredUserMsg: "opted in cross streamer",
		FilteredAIReply: "shared lore",
		CreatedAt:       base.Add(3 * time.Minute),
	})
	if err != nil {
		t.Fatalf("insert epB1: %v", err)
	}

	epC1, err := database.InsertMemoryEpisode(ctx, &MemoryEpisode{
		ChannelID:       chC,
		CardID:          &card1,
		CardName:        "Forsen",
		ViewerTwitchID:  7001,
		ViewerLogin:     "viewer_c",
		Handler:         "ai",
		UserMsg:         "private channel secret",
		AIReply:         "must not leak",
		FilteredUserMsg: "private channel secret",
		FilteredAIReply: "must not leak",
		CreatedAt:       base.Add(4 * time.Minute),
	})
	if err != nil {
		t.Fatalf("insert epC1: %v", err)
	}
	_ = epC1

	idsOf := func(eps []MemoryEpisode) []uuid.UUID {
		out := make([]uuid.UUID, len(eps))
		for i, ep := range eps {
			out[i] = ep.ID
		}
		return out
	}

	// Same-card scope.
	sameCard, err := database.ListMemoryCandidates(ctx, MemoryQueryFilter{
		ChannelID: chA,
		CardID:    &card1,
	})
	if err != nil {
		t.Fatalf("same-card query: %v", err)
	}
	if !slices.Equal(idsOf(sameCard), []uuid.UUID{epA1}) {
		t.Fatalf("same-card ids = %v, want [%s]", idsOf(sameCard), epA1)
	}
	if sameCard[0].Importance != 1.0 || !slices.Equal(sameCard[0].Embedding, []float32{0.25, 0.5, -0.75}) {
		t.Fatalf("unexpected epA1 fields: importance=%v embedding=%v", sameCard[0].Importance, sameCard[0].Embedding)
	}

	// Cross-char scope (newest first).
	crossChar, err := database.ListMemoryCandidates(ctx, MemoryQueryFilter{
		ChannelID: chA,
		CardID:    &card1,
		CrossChar: true,
	})
	if err != nil {
		t.Fatalf("cross-char query: %v", err)
	}
	if !slices.Equal(idsOf(crossChar), []uuid.UUID{epA2, epA1}) {
		t.Fatalf("cross-char ids = %v, want [%s %s]", idsOf(crossChar), epA2, epA1)
	}

	// Cross-streamer scope includes opted-in chB on card1, never non-opted-in chC.
	crossStreamer, err := database.ListMemoryCandidates(ctx, MemoryQueryFilter{
		ChannelID:     chA,
		CardID:        &card1,
		CrossStreamer: true,
	})
	if err != nil {
		t.Fatalf("cross-streamer query: %v", err)
	}
	if !slices.Equal(idsOf(crossStreamer), []uuid.UUID{epB1, epA1}) {
		t.Fatalf("cross-streamer ids = %v, want [%s %s]", idsOf(crossStreamer), epB1, epA1)
	}

	// Viewer filter.
	viewerOnly, err := database.ListMemoryCandidates(ctx, MemoryQueryFilter{
		ChannelID:      chA,
		ViewerTwitchID: 5002,
		CrossChar:      true,
	})
	if err != nil {
		t.Fatalf("viewer filter query: %v", err)
	}
	if !slices.Equal(idsOf(viewerOnly), []uuid.UUID{epA2}) {
		t.Fatalf("viewer ids = %v, want [%s]", idsOf(viewerOnly), epA2)
	}

	// TouchMemoryEpisodesUsed.
	usedAt := base.Add(30 * time.Minute)
	if err := database.TouchMemoryEpisodesUsed(ctx, []uuid.UUID{epA1}, usedAt); err != nil {
		t.Fatalf("touch: %v", err)
	}
	afterTouch, err := database.ListMemoryCandidates(ctx, MemoryQueryFilter{
		ChannelID: chA,
		CrossChar: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, ep := range afterTouch {
		if ep.ID == epA1 && (ep.LastUsedAt == nil || !ep.LastUsedAt.Equal(usedAt)) {
			t.Fatalf("epA1 last_used_at = %v, want %v", ep.LastUsedAt, usedAt)
		}
		if ep.ID == epA2 && ep.LastUsedAt != nil {
			t.Fatalf("epA2 last_used_at should be nil, got %v", ep.LastUsedAt)
		}
	}

	// Panel listing omits embedding and searches case-insensitively across columns.
	panelAll, err := database.ListMemoryEpisodesForPanel(ctx, chA, "", 10)
	if err != nil {
		t.Fatalf("panel list: %v", err)
	}
	if len(panelAll) != 2 || panelAll[0].Embedding != nil || panelAll[1].Embedding != nil {
		t.Fatalf("panel list unexpected: len=%d emb0=%v emb1=%v", len(panelAll), panelAll[0].Embedding, panelAll[1].Embedding)
	}
	panelSearch, err := database.ListMemoryEpisodesForPanel(ctx, chA, "INSEKTE", 10)
	if err != nil {
		t.Fatalf("panel search: %v", err)
	}
	if !slices.Equal(idsOf(panelSearch), []uuid.UUID{epA2}) {
		t.Fatalf("panel search ids = %v, want [%s]", idsOf(panelSearch), epA2)
	}
	panelSearchUnderscore, err := database.ListMemoryEpisodesForPanel(ctx, chA, "baj_one", 10)
	if err != nil {
		t.Fatalf("panel search underscore: %v", err)
	}
	if !slices.Equal(idsOf(panelSearchUnderscore), []uuid.UUID{epA1}) {
		t.Fatalf("panel search underscore ids = %v, want [%s]", idsOf(panelSearchUnderscore), epA1)
	}

	// Viewer profile: missing returns (nil, nil).
	missing, err := database.GetMemoryViewerProfile(ctx, chA, card1, 9999, false)
	if err != nil || missing != nil {
		t.Fatalf("missing profile = (%v, %v), want (nil, nil)", missing, err)
	}

	// Increment turn count + upsert facts + increment preserving facts (scoped to card1).
	cnt, err := database.IncrementMemoryViewerTurnCount(ctx, chA, card1, 5001, "baj_one")
	if err != nil || cnt != 1 {
		t.Fatalf("first increment = (%d, %v), want (1, nil)", cnt, err)
	}
	if err := database.UpsertMemoryViewerProfile(ctx, &MemoryViewerProfile{
		ChannelID:      chA,
		CardID:         card1,
		ViewerTwitchID: 5001,
		ViewerLogin:    "baj_one",
		Facts:          []string{"owns a cat", "lives in Sweden"},
	}); err != nil {
		t.Fatalf("upsert auto-inc: %v", err)
	}
	cnt, err = database.IncrementMemoryViewerTurnCount(ctx, chA, card1, 5001, "baj_one_renamed")
	if err != nil || cnt != 3 {
		t.Fatalf("increment after upsert = (%d, %v), want (3, nil)", cnt, err)
	}
	prof, err := database.GetMemoryViewerProfile(ctx, chA, card1, 5001, false)
	if err != nil || prof == nil {
		t.Fatalf("get profile: (%v, %v)", prof, err)
	}
	if prof.ViewerLogin != "baj_one_renamed" || prof.TurnCount != 3 || !slices.Equal(prof.Facts, []string{"owns a cat", "lives in Sweden"}) {
		t.Fatalf("unexpected profile: %+v", prof)
	}
	// With crossChar=false, card2 must not see card1's profile.
	otherCardProf, err := database.GetMemoryViewerProfile(ctx, chA, card2, 5001, false)
	if err != nil || otherCardProf != nil {
		t.Fatalf("card2 crossChar=false leaked card1 profile: (%+v, %v)", otherCardProf, err)
	}
	// With crossChar=true, card2 can see the merged channel profile.
	crossCardProf, err := database.GetMemoryViewerProfile(ctx, chA, card2, 5001, true)
	if err != nil || crossCardProf == nil || !slices.Equal(crossCardProf.Facts, []string{"owns a cat", "lives in Sweden"}) {
		t.Fatalf("card2 crossChar=true profile: (%+v, %v)", crossCardProf, err)
	}

	// TouchMemoryViewerProfileUsed sets last_used_at and survives UpsertMemoryViewerProfile.
	profUsedAt := base.Add(45 * time.Minute)
	if err := database.TouchMemoryViewerProfileUsed(ctx, chA, card1, 5001, false, profUsedAt); err != nil {
		t.Fatalf("touch viewer profile: %v", err)
	}
	prof, err = database.GetMemoryViewerProfile(ctx, chA, card1, 5001, false)
	if err != nil || prof.LastUsedAt == nil || !prof.LastUsedAt.Equal(profUsedAt) {
		t.Fatalf("after touch viewer profile: last_used_at=%v want=%v err=%v", prof.LastUsedAt, profUsedAt, err)
	}

	// Upsert with explicit TurnCount preserves last_used_at.
	if err := database.UpsertMemoryViewerProfile(ctx, &MemoryViewerProfile{
		ChannelID:      chA,
		CardID:         card1,
		ViewerTwitchID: 5001,
		ViewerLogin:    "baj_one_renamed",
		Facts:          []string{"owns two cats"},
		TurnCount:      10,
	}); err != nil {
		t.Fatalf("upsert explicit turn_count: %v", err)
	}
	prof, err = database.GetMemoryViewerProfile(ctx, chA, card1, 5001, false)
	if err != nil || prof.TurnCount != 10 || !slices.Equal(prof.Facts, []string{"owns two cats"}) || prof.LastUsedAt == nil || !prof.LastUsedAt.Equal(profUsedAt) {
		t.Fatalf("after explicit upsert: %+v, err=%v", prof, err)
	}

	// List viewer profiles with search includes last_used_at and joined card name.
	profiles, err := database.ListMemoryViewerProfiles(ctx, chA, "CATS", 10)
	if err != nil || len(profiles) != 1 || profiles[0].ViewerTwitchID != 5001 || profiles[0].CardName == "" || profiles[0].LastUsedAt == nil || !profiles[0].LastUsedAt.Equal(profUsedAt) {
		t.Fatalf("list profiles search: %+v, err=%v", profiles, err)
	}

	// Delete episode is channel-scoped.
	if err := database.DeleteMemoryEpisode(ctx, chB, epA1); err != nil {
		t.Fatalf("wrong-channel delete: %v", err)
	}
	if err := database.DeleteMemoryEpisode(ctx, chA, epA1); err != nil {
		t.Fatalf("delete epA1: %v", err)
	}
	remaining, err := database.ListMemoryEpisodesForPanel(ctx, chA, "", 10)
	if err != nil || !slices.Equal(idsOf(remaining), []uuid.UUID{epA2}) {
		t.Fatalf("after delete epA1: %v, err=%v", idsOf(remaining), err)
	}

	// Prune keeps newest N in chA without touching chB.
	var newestID uuid.UUID
	for i := range 4 {
		id, err := database.InsertMemoryEpisode(ctx, &MemoryEpisode{
			ChannelID: chA,
			CardID:    &card1,
			CardName:  "Forsen",
			Handler:   "ai",
			UserMsg:   "m",
			AIReply:   "r",
			CreatedAt: base.Add(time.Duration(10+i) * time.Minute),
		})
		if err != nil {
			t.Fatal(err)
		}
		newestID = id
	}
	if err := database.PruneOldMemoryEpisodes(ctx, chA, 2); err != nil {
		t.Fatalf("prune: %v", err)
	}
	pruned, err := database.ListMemoryEpisodesForPanel(ctx, chA, "", 10)
	if err != nil || len(pruned) != 2 || pruned[0].ID != newestID {
		t.Fatalf("after prune: len=%d ids=%v want newest=%s, err=%v", len(pruned), idsOf(pruned), newestID, err)
	}
	chBEps, err := database.ListMemoryEpisodesForPanel(ctx, chB, "", 10)
	if err != nil || len(chBEps) != 1 {
		t.Fatalf("prune touched chB: %v, err=%v", chBEps, err)
	}

	// Delete a single card's viewer profile without touching other cards, then ClearChannelMemory.
	if err := database.UpsertMemoryViewerProfile(ctx, &MemoryViewerProfile{
		ChannelID:      chA,
		CardID:         card2,
		ViewerTwitchID: 5001,
		ViewerLogin:    "baj_one_renamed",
		Facts:          []string{"likes card2"},
	}); err != nil {
		t.Fatalf("seed card2 profile for 5001: %v", err)
	}
	if err := database.DeleteMemoryViewerProfile(ctx, chA, card1, 5001); err != nil {
		t.Fatalf("delete profile for card1: %v", err)
	}
	if p1, err := database.GetMemoryViewerProfile(ctx, chA, card1, 5001, false); err != nil || p1 != nil {
		t.Fatalf("expected card1 profile deleted, got %+v err=%v", p1, err)
	}
	if p2, err := database.GetMemoryViewerProfile(ctx, chA, card2, 5001, false); err != nil || p2 == nil {
		t.Fatalf("expected card2 profile preserved, got %+v err=%v", p2, err)
	}
	if err := database.DeleteMemoryViewerProfile(ctx, chA, uuid.Nil, 5001); err != nil {
		t.Fatalf("delete remaining profiles for viewer 5001: %v", err)
	}
	if _, err := database.IncrementMemoryViewerTurnCount(ctx, chA, card2, 5002, "eg_enjoyer"); err != nil {
		t.Fatal(err)
	}
	if err := database.ClearChannelMemory(ctx, chA); err != nil {
		t.Fatalf("clear channel: %v", err)
	}
	clearedEps, err := database.ListMemoryEpisodesForPanel(ctx, chA, "", 10)
	if err != nil || len(clearedEps) != 0 {
		t.Fatalf("cleared eps = %d, err=%v", len(clearedEps), err)
	}
	clearedProfs, err := database.ListMemoryViewerProfiles(ctx, chA, "", 10)
	if err != nil || len(clearedProfs) != 0 {
		t.Fatalf("cleared profs = %d, err=%v", len(clearedProfs), err)
	}
	chBAfterClear, err := database.ListMemoryEpisodesForPanel(ctx, chB, "", 10)
	if err != nil || len(chBAfterClear) != 1 {
		t.Fatalf("clear touched chB: len=%d, err=%v", len(chBAfterClear), err)
	}
}
