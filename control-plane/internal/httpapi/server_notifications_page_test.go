package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// T-53: notifications-page endpoint coverage — paged listing with
// X-Total-Count, single delete, and delete-all. All recipient-scoped.

func seedNotifications(t *testing.T, store storage.NotificationStore, userID, squadID string, n int) []*domain.Notification {
	t.Helper()
	ctx := context.Background()
	out := make([]*domain.Notification, 0, n)
	for i := 0; i < n; i++ {
		notif, err := store.CreateNotification(ctx, &domain.Notification{
			UserID:   userID,
			SquadID:  squadID,
			Type:     domain.NotificationTaskFailed,
			Severity: domain.NotificationError,
			Message:  "boom",
		})
		require.NoError(t, err)
		out = append(out, notif)
	}
	return out
}

func TestNotificationsPagePagedListing(t *testing.T) {
	t.Parallel()

	store := storage.NewMemoryStore()
	handler := New(testConfig(), store)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{"name": "t53-page"}, http.StatusCreated, &squad)
	var owner domain.User
	doJSON(t, handler, http.MethodGet, pathAuthMe, nil, http.StatusOK, &owner)

	seedNotifications(t, store, owner.ID, squad.ID, 5)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/notifications?limit=2&offset=0", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "5", rec.Header().Get("X-Total-Count"))

	var page1 []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page1))
	require.Len(t, page1, 2)

	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/notifications?limit=2&offset=4", nil)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	require.Equal(t, http.StatusOK, rec2.Code)
	require.Equal(t, "5", rec2.Header().Get("X-Total-Count"))
	var page3 []map[string]any
	require.NoError(t, json.Unmarshal(rec2.Body.Bytes(), &page3))
	require.Len(t, page3, 1, "offset 4 of 5 with limit 2 yields the final row")

	// Bad offset is rejected.
	req3 := httptest.NewRequest(http.MethodGet, "/api/v1/notifications?offset=-1", nil)
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	require.Equal(t, http.StatusBadRequest, rec3.Code)
}

func TestNotificationsPageDeleteOne(t *testing.T) {
	t.Parallel()

	store := storage.NewMemoryStore()
	handler := New(testConfig(), store)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{"name": "t53-del"}, http.StatusCreated, &squad)
	var owner domain.User
	doJSON(t, handler, http.MethodGet, pathAuthMe, nil, http.StatusOK, &owner)

	notifs := seedNotifications(t, store, owner.ID, squad.ID, 2)

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/notifications/"+notifs[0].ID, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNoContent, rec.Code)

	// The deleted row is gone; the other survives.
	req2 := httptest.NewRequest(http.MethodDelete, "/api/v1/notifications/"+notifs[0].ID, nil)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	require.Equal(t, http.StatusNotFound, rec2.Code)

	req3 := httptest.NewRequest(http.MethodGet, "/api/v1/notifications", nil)
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	var remaining []map[string]any
	require.NoError(t, json.Unmarshal(rec3.Body.Bytes(), &remaining))
	require.Len(t, remaining, 1)
	require.Equal(t, notifs[1].ID, remaining[0]["id"])
}

func TestNotificationsPageDeleteAll(t *testing.T) {
	t.Parallel()

	store := storage.NewMemoryStore()
	handler := New(testConfig(), store)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{"name": "t53-delall"}, http.StatusCreated, &squad)
	var owner domain.User
	doJSON(t, handler, http.MethodGet, pathAuthMe, nil, http.StatusOK, &owner)

	seedNotifications(t, store, owner.ID, squad.ID, 3)
	// A second user's notifications must survive the caller's delete-all.
	other := domain.User{Email: "t53-other@example.com", Name: "Other"}
	created, err := store.UpsertUser(context.Background(), &other)
	require.NoError(t, err)
	seedNotifications(t, store, created.ID, squad.ID, 2)

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/notifications/all", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	var body map[string]int
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, 3, body["deleted"])

	list, err := store.ListNotifications(context.Background(), owner.ID, false, 100)
	require.NoError(t, err)
	require.Empty(t, list)

	otherList, err := store.ListNotifications(context.Background(), created.ID, false, 100)
	require.NoError(t, err)
	require.Len(t, otherList, 2, "delete-all is scoped to the caller")
}
