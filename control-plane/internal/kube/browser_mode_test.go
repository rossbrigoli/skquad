package kube

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

func TestSyncBrowserModeFansOutOnlyOnChange(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := storage.NewMemoryStore()
	user, err := store.UpsertUser(ctx, &domain.User{Email: "br-mode@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "Mode", OwnerID: user.ID, Namespace: "squad-mode"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		if _, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: name}); err != nil {
			t.Fatal(err)
		}
	}

	steps := []struct {
		name     string
		perAgent bool
		want     int
	}{
		{"first start, flag off: record only", false, 0},
		{"restart, flag off", false, 0},
		{"flag turned on", true, 2},
		{"restart, flag on: re-sync (repairs a rollback below S-375)", true, 2},
		{"flag turned off", false, 2},
		{"restart, flag off again", false, 0},
	}
	for _, step := range steps {
		got, err := SyncBrowserMode(ctx, store, step.perAgent)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if got != step.want {
			t.Fatalf("%s: enqueued %d, want %d", step.name, got, step.want)
		}
	}
	for _, key := range []string{domain.PlatformSettingBrowserPerAgentApplied, domain.PlatformSettingBrowserPerAgentSynced} {
		if v, _, _ := store.GetPlatformSetting(ctx, key); v != "false" {
			t.Fatalf("%s = %q, want false", key, v)
		}
	}
}

// A crash after the mode was applied but before the re-sync was recorded
// repeats the re-sync at the next start.
func TestSyncBrowserModeRetriesAnUnrecordedResync(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := storage.NewMemoryStore()
	user, err := store.UpsertUser(ctx, &domain.User{Email: "br-mode-crash@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "ModeCrash", OwnerID: user.ID, Namespace: "squad-mode-crash"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPlatformSetting(ctx, domain.PlatformSettingBrowserPerAgentSynced, "false", "test"); err != nil {
		t.Fatal(err)
	}
	// Applied already says true, synced still says false.
	if err := store.SetPlatformSetting(ctx, domain.PlatformSettingBrowserPerAgentApplied, "true", "test"); err != nil {
		t.Fatal(err)
	}
	got, err := SyncBrowserMode(ctx, store, true)
	if err != nil {
		t.Fatal(err)
	}
	if got != 1 {
		t.Fatalf("enqueued %d, want 1", got)
	}
}

func TestSyncBrowserModeFirstStartWithFlagOnFansOut(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := storage.NewMemoryStore()
	user, err := store.UpsertUser(ctx, &domain.User{Email: "br-mode-on@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "ModeOn", OwnerID: user.ID, Namespace: "squad-mode-on"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "a"}); err != nil {
		t.Fatal(err)
	}
	got, err := SyncBrowserMode(ctx, store, true)
	if err != nil {
		t.Fatal(err)
	}
	if got != 1 {
		t.Fatalf("enqueued %d, want 1", got)
	}
}

type failingModeStore struct {
	*storage.MemoryStore
	failures int
}

func (f *failingModeStore) GetPlatformSetting(ctx context.Context, key string) (string, bool, error) {
	if f.failures > 0 {
		f.failures--
		return "", false, errors.New("db down")
	}
	return f.MemoryStore.GetPlatformSetting(ctx, key)
}

// A failed startup sync is retried until the mode is stored.
func TestRunBrowserModeSyncRetriesUntilStored(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store := &failingModeStore{MemoryStore: storage.NewMemoryStore(), failures: 1}
	RunBrowserModeSync(ctx, store, true)
	if ctx.Err() != nil {
		t.Fatal("RunBrowserModeSync did not finish")
	}
	if v, _, _ := store.MemoryStore.GetPlatformSetting(ctx, domain.PlatformSettingBrowserPerAgentApplied); v != "true" {
		t.Fatalf("applied mode = %q, want true after a retry", v)
	}
}
