package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// T-53: notifications page endpoints — DELETE /notifications/{id} and
// the collection DELETE /notifications (delete all). Both are recipient-
// scoped: another user's rows 404, and delete-all only ever touches the
// caller's own list.

func s53Notification(t *testing.T, store storage.NotificationStore, userID, squadID string) *domain.Notification {
	t.Helper()
	n, err := store.CreateNotification(context.Background(), &domain.Notification{
		UserID:   userID,
		SquadID:  squadID,
		Type:     domain.NotificationTaskFailed,
		Severity: domain.NotificationError,
		Message:  "task failed",
	})
	require.NoError(t, err)
	return n
}

func TestT53DeleteNotification(t *testing.T) {
	t.Parallel()
	handler, store := s193OIDCHandler(t)
	ctx := context.Background()

	var alice domain.User
	doJSONAuth(t, handler, authAlice, http.MethodGet, pathAuthMe, nil, http.StatusOK, &alice)
	var squad domain.Squad
	doJSONAuth(t, handler, authAdmin, http.MethodPost, pathSquads, map[string]any{"name": "t53-del"}, http.StatusCreated, &squad)

	n := s53Notification(t, store, alice.ID, squad.ID)

	// Unknown id 404s.
	doAuthStatus(t, handler, authAlice, http.MethodDelete, "/api/v1/notifications/does-not-exist", http.StatusNotFound)

	// Recipient deletes their own row.
	doAuthStatus(t, handler, authAlice, http.MethodDelete, "/api/v1/notifications/"+n.ID, http.StatusNoContent)
	list, err := store.ListNotifications(ctx, alice.ID, false, 100)
	require.NoError(t, err)
	require.Empty(t, list)

	// Second delete 404s — the row is gone.
	doAuthStatus(t, handler, authAlice, http.MethodDelete, "/api/v1/notifications/"+n.ID, http.StatusNotFound)
}

func TestT53DeleteNotificationIsRecipientScoped(t *testing.T) {
	t.Parallel()
	handler, store := s193OIDCHandler(t)
	ctx := context.Background()

	var alice domain.User
	doJSONAuth(t, handler, authAlice, http.MethodGet, pathAuthMe, nil, http.StatusOK, &alice)
	var admin domain.User
	doJSONAuth(t, handler, authAdmin, http.MethodGet, pathAuthMe, nil, http.StatusOK, &admin)
	var squad domain.Squad
	doJSONAuth(t, handler, authAdmin, http.MethodPost, pathSquads, map[string]any{"name": "t53-scope"}, http.StatusCreated, &squad)

	// A notification owned by the admin user must not be deletable by
	// Alice — the id 404s for her without leaking existence.
	n := s53Notification(t, store, admin.ID, squad.ID)
	doAuthStatus(t, handler, authAlice, http.MethodDelete, "/api/v1/notifications/"+n.ID, http.StatusNotFound)

	list, err := store.ListNotifications(ctx, admin.ID, false, 100)
	require.NoError(t, err)
	require.Len(t, list, 1)
}

func TestT53DeleteAllNotifications(t *testing.T) {
	t.Parallel()
	handler, store := s193OIDCHandler(t)
	ctx := context.Background()

	var alice domain.User
	doJSONAuth(t, handler, authAlice, http.MethodGet, pathAuthMe, nil, http.StatusOK, &alice)
	var admin domain.User
	doJSONAuth(t, handler, authAdmin, http.MethodGet, pathAuthMe, nil, http.StatusOK, &admin)
	var squad domain.Squad
	doJSONAuth(t, handler, authAdmin, http.MethodPost, pathSquads, map[string]any{"name": "t53-delall"}, http.StatusCreated, &squad)

	// Alice: one read + one unread. Admin: one of their own.
	n1 := s53Notification(t, store, alice.ID, squad.ID)
	n2 := s53Notification(t, store, alice.ID, squad.ID)
	_, err := store.MarkNotificationRead(ctx, alice.ID, n1.ID)
	require.NoError(t, err)
	theirs := s53Notification(t, store, admin.ID, squad.ID)

	var res map[string]int
	doJSONAuth(t, handler, authAlice, http.MethodDelete, "/api/v1/notifications", nil, http.StatusOK, &res)
	require.Equal(t, 2, res["deleted"])

	mine, err := store.ListNotifications(ctx, alice.ID, false, 100)
	require.NoError(t, err)
	require.Empty(t, mine)

	// The other user's list is untouched.
	theirsList, err := store.ListNotifications(ctx, admin.ID, false, 100)
	require.NoError(t, err)
	require.Len(t, theirsList, 1)
	require.Equal(t, theirs.ID, theirsList[0].ID)

	// Empty list ⇒ deleted: 0, still 200.
	doJSONAuth(t, handler, authAlice, http.MethodDelete, "/api/v1/notifications", nil, http.StatusOK, &res)
	require.Equal(t, 0, res["deleted"])
}
