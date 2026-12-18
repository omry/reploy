package deploy

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/omry/reploy/internal/blueprint"
	"github.com/omry/reploy/internal/canonical"
)

func runHistoryRecordFixtureV1(t *testing.T, id string, at string) RunHistoryRecordV1 {
	owner := settledAppOwnerFixtureV1(t, id)
	owner.RetentionAt = at
	return projectRunHistoryRecordV1(owner)
}

func writeRunHistoryFixtureV1(t *testing.T, dir string, records ...RunHistoryRecordV1) RunHistoryV1 {
	t.Helper()
	history := NewRunHistoryV1()
	history.EffectiveNow = "2026-01-01T00:00:00Z"
	for _, record := range records {
		history.EffectiveNow = max(history.EffectiveNow, record.RetentionAt())
	}
	history.Records = append(history.Records, records...)
	if err := writeRunHistoryPathV1(filepath.Join(dir, ".reploy", runHistoryFilenameV1), history); err != nil {
		t.Fatal(err)
	}
	return history
}

func readRunHistoryFixtureV1(t *testing.T, dir string) (RunHistoryV1, []byte) {
	t.Helper()
	path := filepath.Join(dir, ".reploy", runHistoryFilenameV1)
	history, _, err := readRunHistoryPathV1(path)
	if err != nil {
		t.Fatal(err)
	}
	content, _ := os.ReadFile(path)
	return history, content
}

func historyTimeV1(hours int) string {
	return formatCanonicalTimeV1(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(hours) * time.Hour))
}

func TestRunHistoryV1ReadRejectsInvalidFilesWithoutRepair(t *testing.T) {
	valid := NewRunHistoryV1()
	valid.EffectiveNow = historyTimeV1(5)
	valid.Records = []RunHistoryRecordV1{runHistoryRecordFixtureV1(t, "run-0000000000000001", historyTimeV1(1)), runHistoryRecordFixtureV1(t, "run-0000000000000002", historyTimeV1(2))}
	encode := func(mutate func(*RunHistoryV1)) []byte {
		history := valid
		history.Records = append([]RunHistoryRecordV1{}, valid.Records...)
		mutate(&history)
		content, err := canonical.Marshal(history)
		if err != nil {
			t.Fatal(err)
		}
		return content
	}
	validContent := encode(func(*RunHistoryV1) {})
	for name, content := range map[string][]byte{
		"oversize":      bytes.Repeat([]byte(" "), maxRunHistoryBytesV1+1),
		"unknown field": bytes.Replace(validContent, []byte(`{"effective_now"`), []byte(`{"debug":"x","effective_now"`), 1),
		"noncanonical":  append(append([]byte{}, validContent...), '\n'),
		"schema":        encode(func(history *RunHistoryV1) { history.Schema = "run-history-v2" }),
		"evicted count": encode(func(history *RunHistoryV1) { history.EvictedCount = "01" }),
		"duplicate run": encode(func(history *RunHistoryV1) { history.Records[1].Run.RunID = history.Records[0].Run.RunID }),
		"unsorted": encode(func(history *RunHistoryV1) {
			history.Records[0], history.Records[1] = history.Records[1], history.Records[0]
		}),
		"both times":      encode(func(history *RunHistoryV1) { history.Records[0].AbandonedAt = historyTimeV1(1) }),
		"no time":         encode(func(history *RunHistoryV1) { history.Records[0].SettledAt = "" }),
		"live retention":  encode(func(history *RunHistoryV1) { history.Records[0].Run.RetentionAt = historyTimeV1(1) }),
		"after clock":     encode(func(history *RunHistoryV1) { history.EffectiveNow = historyTimeV1(1) }),
		"missing clock":   encode(func(history *RunHistoryV1) { history.EffectiveNow = "" }),
		"unverified":      encode(func(history *RunHistoryV1) { history.Records[0].Run.CleanupState = AppRunCleanupFailedV1 }),
		"missing records": encode(func(history *RunHistoryV1) { history.Records = nil }),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, runHistoryFilenameV1)
			if err := os.WriteFile(path, content, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := readRunHistoryPathV1(path); err == nil {
				t.Fatal("accepted invalid history")
			}
			if after, _ := os.ReadFile(path); !bytes.Equal(after, content) {
				t.Fatal("read repaired history")
			}
		})
	}
	dir := t.TempDir()
	if history, found, err := readRunHistoryPathV1(filepath.Join(dir, runHistoryFilenameV1)); err != nil || found || len(history.Records) != 0 {
		t.Fatalf("absent history = %#v, %t, %v", history, found, err)
	}
	if err := os.Mkdir(filepath.Join(dir, runHistoryFilenameV1), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readRunHistoryPathV1(filepath.Join(dir, runHistoryFilenameV1)); err == nil {
		t.Fatal("accepted a non-regular history path")
	}
}

func TestRunHistoryV1BoundAdmitsRetainedAndProtectedMaximum(t *testing.T) {
	if maxRunHistoryBytesV1 != 16*1024+(1000+256)*(8*1024+2) {
		t.Fatalf("history bound = %d", maxRunHistoryBytesV1)
	}
	// Grow escaped text until the actual canonical record nearly fills 8 KiB.
	template := settledAppOwnerFixtureV1(t, "run-0000000000000000")
	template.RetentionAt = historyTimeV1(1)
	for _, field := range []*string{&template.CommandName, &template.Environment, &template.GenerationReference, &template.DaemonID, &template.ContainerName} {
		for len(*field) < maxAppTextBytesV1 {
			*field += `"`
			if validateAppInvocationV1(template) != nil {
				*field = (*field)[:len(*field)-1]
				break
			}
		}
	}
	content, err := canonical.Marshal(projectRunHistoryRecordV1(template))
	if err != nil || len(content) < maxAppRecordBytesV1-16 || len(content) > maxAppRecordBytesV1 {
		t.Fatalf("record size = %d, %v", len(content), err)
	}
	history := NewRunHistoryV1()
	history.EffectiveNow = template.RetentionAt
	for index := range maxRunHistoryRecordsV1 {
		owner := template
		owner.RunID = fmt.Sprintf("run-%016x", index)
		history.Records = append(history.Records, projectRunHistoryRecordV1(owner))
	}
	path := filepath.Join(t.TempDir(), runHistoryFilenameV1)
	if err := writeRunHistoryPathV1(path, history); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Size() > maxRunHistoryBytesV1 {
		t.Fatalf("maximum history size = %v, %v", info, err)
	}
	if read, _, err := readRunHistoryPathV1(path); err != nil || len(read.Records) != maxRunHistoryRecordsV1 {
		t.Fatalf("maximum history read = %d, %v", len(read.Records), err)
	}
	history.Records = append(history.Records, history.Records[0])
	if err := validateRunHistoryV1(history); err == nil {
		t.Fatal("accepted more than the retained and protected maximum")
	}
}

func TestPruneRunHistoryV1RetentionPolicy(t *testing.T) {
	records := func(count int) []RunHistoryRecordV1 {
		result := []RunHistoryRecordV1{}
		for index := range count {
			result = append(result, runHistoryRecordFixtureV1(t, fmt.Sprintf("run-%016x", index+1), historyTimeV1(index)))
		}
		return result
	}
	for _, test := range []struct {
		name      string
		count     int
		settings  blueprint.RunHistorySettings
		protected int
		wallHours int
		wantKept  int
		wantClock string
	}{
		{name: "default count has no age", count: 101, settings: blueprint.RunHistorySettings{Limit: 100}, wallHours: 24 * 3650, wantKept: 100},
		{name: "maximum count", count: 1001, settings: blueprint.RunHistorySettings{Limit: 1000}, wallHours: 1001, wantKept: 1000},
		{name: "count zero keeps protected backlog", count: 4, protected: 2, wallHours: 5, wantKept: 2},
		{name: "explicit age", count: 4, settings: blueprint.RunHistorySettings{Limit: 100, MaxAgeSeconds: 7200}, wallHours: 4, wantKept: 2},
		{name: "age spares protected", count: 4, protected: 4, settings: blueprint.RunHistorySettings{Limit: 0, MaxAgeSeconds: 1}, wallHours: 100, wantKept: 4},
		{name: "rollback keeps effective clock", count: 4, settings: blueprint.RunHistorySettings{Limit: 100, MaxAgeSeconds: 3600}, wallHours: -100, wantKept: 2, wantClock: historyTimeV1(3)},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir, lock := appRunTestLockV1(t)
			history := writeRunHistoryFixtureV1(t, dir, records(test.count)...)
			owners := []AppInvocationV1{}
			for _, record := range history.Records[:test.protected] {
				owner := record.Run
				owner.RetentionAt = record.RetentionAt()
				owners = append(owners, owner)
			}
			if test.protected != 0 {
				commitAppOwnersV1(t, lock, owners...)
			}
			if err := pruneRunHistoryPathV1(filepath.Join(dir, ".reploy"), test.settings, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(test.wallHours)*time.Hour)); err != nil {
				t.Fatal(err)
			}
			pruned, _ := readRunHistoryFixtureV1(t, dir)
			if test.wantKept == 0 && pruned.OldestRetainedAt() != "" || test.wantKept != 0 && pruned.OldestRetainedAt() != pruned.Records[0].SettledAt {
				t.Fatalf("oldest retained = %q", pruned.OldestRetainedAt())
			}
			wantClock := max(test.wantClock, historyTimeV1(test.wallHours))
			if len(pruned.Records) != test.wantKept || pruned.EvictedCount != strconv.Itoa(test.count-test.wantKept) || pruned.EffectiveNow != wantClock {
				t.Fatalf("pruned = %d records, evicted %s, clock %s", len(pruned.Records), pruned.EvictedCount, pruned.EffectiveNow)
			}
			for index, owner := range owners {
				if pruned.Records[index].Run.RunID != owner.RunID {
					t.Fatalf("protected record %s was evicted", owner.RunID)
				}
			}
			if test.settings.Limit != 0 && pruned.Records[len(pruned.Records)-1].Run.RunID != history.Records[len(history.Records)-1].Run.RunID {
				t.Fatal("prune evicted the newest record")
			}
		})
	}
}

func TestPruneRunHistoryV1WriteFailure(t *testing.T) {
	for _, phase := range []string{"replace", "sync", "unreadable"} {
		t.Run(phase, func(t *testing.T) {
			dir, lock := appRunTestLockV1(t)
			before := writeRunHistoryFixtureV1(t, dir,
				runHistoryRecordFixtureV1(t, "run-0000000000000001", historyTimeV1(1)),
				runHistoryRecordFixtureV1(t, "run-0000000000000002", historyTimeV1(2)))
			owner := before.Records[0].Run
			owner.RetentionAt = before.Records[0].RetentionAt()
			commitAppOwnersV1(t, lock, owner)
			state := filepath.Join(dir, ".reploy")
			queue := filepath.Join(state, liveRunQueueFilenameV1)
			owners, err := os.ReadFile(queue)
			if err != nil {
				t.Fatal(err)
			}
			fault := errors.New("injected write error")
			replace, syncDir := replaceAtomicStateFile, syncAtomicStateFileDirectory
			t.Cleanup(func() { replaceAtomicStateFile, syncAtomicStateFileDirectory = replace, syncDir })
			if phase == "replace" {
				replaceAtomicStateFile = func(string, string) error { return fault }
			} else {
				syncAtomicStateFileDirectory = func(dir string) error {
					if phase == "unreadable" {
						if err := os.WriteFile(filepath.Join(dir, runHistoryFilenameV1), []byte("{"), 0o600); err != nil {
							t.Fatal(err)
						}
					}
					return fault
				}
			}
			wall := time.Now()
			err = pruneRunHistoryPathV1(state, blueprint.RunHistorySettings{}, wall)
			if !errors.Is(err, fault) {
				t.Fatalf("lost write error: %v", err)
			}
			if got, err := os.ReadFile(queue); err != nil || !bytes.Equal(got, owners) {
				t.Fatalf("live ownership changed: %v", err)
			}
			if phase == "unreadable" {
				if !errors.Is(err, ErrRunHistoryPruneUnknownV1) {
					t.Fatal(err)
				}
				return
			}
			after, data := readRunHistoryFixtureV1(t, dir)
			if phase == "replace" {
				original, _ := canonical.Marshal(before)
				if !bytes.Equal(data, original) || errors.Is(err, ErrRunHistoryPrunePublishedV1) || errors.Is(err, ErrRunHistoryPruneUnknownV1) {
					t.Fatalf("replacement failure: %v", err)
				}
				return
			}
			if len(after.Records) != 1 || after.Records[0].Run.RunID != owner.RunID || after.EvictedCount != "1" || !errors.Is(err, ErrRunHistoryPrunePublishedV1) {
				t.Fatalf("sync failure: %d records, evicted %s, err %v", len(after.Records), after.EvictedCount, err)
			}
			replaceAtomicStateFile = func(string, string) error {
				t.Fatal("unchanged retry rewrote history")
				return nil
			}
			if err := pruneRunHistoryPathV1(state, blueprint.RunHistorySettings{}, wall); !errors.Is(err, fault) || !errors.Is(err, ErrRunHistoryPrunePublishedV1) {
				t.Fatalf("unchanged retry lost sync failure: %v", err)
			}
			syncAtomicStateFileDirectory = syncDir
			if err := pruneRunHistoryPathV1(state, blueprint.RunHistorySettings{}, wall); err != nil {
				t.Fatal(err)
			}
			if _, retried := readRunHistoryFixtureV1(t, dir); !bytes.Equal(retried, data) {
				t.Fatal("retry changed published history")
			}
		})
	}
}

func TestPruneRunHistoryV1SaturatesAndSeparatesDeployments(t *testing.T) {
	originalNow := runHistoryNowV1
	t.Cleanup(func() { runHistoryNowV1 = originalNow })
	runHistoryNowV1 = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
	first, firstLock := appRunTestLockV1(t)
	second, _ := appRunTestLockV1(t)
	path := filepath.Join(first, ".reploy", runHistoryFilenameV1)
	history := writeRunHistoryFixtureV1(t, first, runHistoryRecordFixtureV1(t, "run-0000000000000001", historyTimeV1(1)), runHistoryRecordFixtureV1(t, "run-0000000000000002", historyTimeV1(2)))
	history.EvictedCount = strconv.FormatUint(math.MaxUint64-1, 10)
	if err := writeRunHistoryPathV1(path, history); err != nil {
		t.Fatal(err)
	}
	writeRunHistoryFixtureV1(t, second, runHistoryRecordFixtureV1(t, "run-0000000000000001", historyTimeV1(1)))
	_, secondBefore := readRunHistoryFixtureV1(t, second)
	if err := pruneRunHistoryPathV1(filepath.Join(first, ".reploy"), blueprint.RunHistorySettings{}, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	pruned, _ := readRunHistoryFixtureV1(t, first)
	if len(pruned.Records) != 0 || pruned.OldestRetainedAt() != "" || pruned.EvictedCount != strconv.FormatUint(math.MaxUint64, 10) {
		t.Fatalf("saturating prune = %#v", pruned)
	}
	if _, secondAfter := readRunHistoryFixtureV1(t, second); !bytes.Equal(secondBefore, secondAfter) {
		t.Fatal("prune changed another deployment's history")
	}
	_, unchanged := readRunHistoryFixtureV1(t, first)
	if err := firstLock.PruneRunHistoryV1(); err != nil {
		t.Fatal(err)
	}
	if _, after := readRunHistoryFixtureV1(t, first); !bytes.Equal(unchanged, after) {
		t.Fatal("prune without eviction or clock change rewrote history")
	}
	empty, emptyLock := appRunTestLockV1(t)
	if err := emptyLock.PruneRunHistoryV1(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(empty, ".reploy", runHistoryFilenameV1)); !os.IsNotExist(err) {
		t.Fatalf("prune created history: %v", err)
	}
}

func TestPruneRunHistoryV1ReadsCommittedStateSettings(t *testing.T) {
	dir, lock := appRunTestLockV1(t)
	payload, err := blueprint.EncodeResolvedDocumentV1(blueprint.Document{
		Blueprint:   blueprint.Metadata{Compatibility: blueprint.Compatibility{Platforms: []blueprint.Platform{stateV1TestPlatform(t)}}},
		Environment: blueprint.Environment{Settings: &blueprint.EnvironmentSettings{RunHistory: &blueprint.RunHistorySettings{Limit: 1}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	state := StateV1{Schema: StateSchemaV1, Blueprint: payload, Platform: stateV1TestPlatform(t), Overlay: EmptyRequestOverlayV1(), BlueprintSource: "fixture", Staging: &StagingStateV1{Schema: StagingStateSchemaV1}}
	if err := lock.CommitStateV1(nil, state); err != nil {
		t.Fatal(err)
	}
	writeRunHistoryFixtureV1(t, dir, runHistoryRecordFixtureV1(t, "run-0000000000000001", historyTimeV1(1)), runHistoryRecordFixtureV1(t, "run-0000000000000002", historyTimeV1(2)))
	if err := lock.PruneRunHistoryV1(); err != nil {
		t.Fatal(err)
	}
	if pruned, _ := readRunHistoryFixtureV1(t, dir); len(pruned.Records) != 1 || pruned.Records[0].Run.RunID != "run-0000000000000002" {
		t.Fatalf("settings prune = %#v", pruned.Records)
	}
	if err := os.WriteFile(filepath.Join(dir, ".reploy", stateFilenameV1), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := lock.PruneRunHistoryV1(); err == nil {
		t.Fatal("pruned with unreadable settings")
	}
}

func TestSettleAppInvocationV1PendingClockSurvivesRollback(t *testing.T) {
	dir, lock := appRunTestLockV1(t)
	a := settledAppOwnerFixtureV1(t, "run-0000000000000001")
	b := settledAppOwnerFixtureV1(t, "run-0000000000000002")
	commitAppOwnersV1(t, lock, a, b)
	now, replace := runHistoryNowV1, replaceAtomicStateFile
	t.Cleanup(func() { runHistoryNowV1, replaceAtomicStateFile = now, replace })
	wall := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	runHistoryNowV1 = func() time.Time { return wall }
	fault := errors.New("history replacement failed")
	replaceAtomicStateFile = func(src, dst string) error {
		if filepath.Base(dst) == runHistoryFilenameV1 {
			return fault
		}
		return replace(src, dst)
	}
	if ok, err := lock.SettleAppInvocationV1(a.RunID); ok || !errors.Is(err, fault) {
		t.Fatalf("interrupted settlement: %t, %v", ok, err)
	}
	replaceAtomicStateFile = replace
	wall = wall.Add(-time.Hour)
	for _, id := range []string{b.RunID, a.RunID} {
		if ok, err := lock.SettleAppInvocationV1(id); !ok || err != nil {
			t.Fatalf("settle %s: %t, %v", id, ok, err)
		}
	}
	settings := blueprint.RunHistorySettings{Limit: 100, MaxAgeSeconds: 1800}
	if err := pruneRunHistoryPathV1(filepath.Join(dir, ".reploy"), settings, wall); err != nil {
		t.Fatal(err)
	}
	history, _ := readRunHistoryFixtureV1(t, dir)
	if len(history.Records) != 2 || history.EvictedCount != "0" || history.EffectiveNow != historyTimeV1(12) {
		t.Fatalf("rollback: %d retained, %s evicted, clock %s", len(history.Records), history.EvictedCount, history.EffectiveNow)
	}
	for _, record := range history.Records {
		if record.RetentionAt() != historyTimeV1(12) {
			t.Fatalf("%s retained at %s", record.Run.RunID, record.RetentionAt())
		}
	}
}

func TestPruneRunHistoryV1IncludesPendingClock(t *testing.T) {
	dir, lock := appRunTestLockV1(t)
	owner := settledAppOwnerFixtureV1(t, "run-0000000000000001")
	owner.RetentionAt = historyTimeV1(12)
	commitAppOwnersV1(t, lock, owner)
	writeRunHistoryFixtureV1(t, dir, runHistoryRecordFixtureV1(t, "run-0000000000000002", historyTimeV1(11)))
	wall := time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC)
	settings := blueprint.RunHistorySettings{Limit: 100, MaxAgeSeconds: 1800}
	if err := pruneRunHistoryPathV1(filepath.Join(dir, ".reploy"), settings, wall); err != nil {
		t.Fatal(err)
	}
	history, _ := readRunHistoryFixtureV1(t, dir)
	if history.EffectiveNow != owner.RetentionAt || len(history.Records) != 0 || history.EvictedCount != "1" {
		t.Fatalf("prune ignored pending clock: %#v", history)
	}
}

func TestSettleAppInvocationV1ConfirmsHistorySyncOnReplay(t *testing.T) {
	dir, lock := appRunTestLockV1(t)
	owner := settledAppOwnerFixtureV1(t, "run-0000000000000001")
	owner.RetentionAt = historyTimeV1(1)
	commitAppOwnersV1(t, lock, owner)
	original := syncAtomicStateFileDirectory
	t.Cleanup(func() { syncAtomicStateFileDirectory = original })
	fault := errors.New("directory sync failed")
	syncAtomicStateFileDirectory = func(string) error { return fault }
	for attempt := 1; attempt <= 2; attempt++ {
		if settled, err := lock.SettleAppInvocationV1(owner.RunID); settled || !errors.Is(err, fault) {
			t.Fatalf("attempt %d: settled=%t err=%v", attempt, settled, err)
		}
		snapshot, err := lock.ReadAppRunSnapshotV1()
		if err != nil || len(snapshot.Queue.AppInvocations) != 1 || snapshot.Queue.AppInvocations[0].RunID != owner.RunID ||
			len(snapshot.History.Records) != 1 || !sameRunHistoryRecordV1(snapshot.History.Records[0], projectRunHistoryRecordV1(owner)) {
			t.Fatalf("attempt %d lost ownership or changed projection: %v", attempt, err)
		}
	}
	_, before := readRunHistoryFixtureV1(t, dir)
	syncAtomicStateFileDirectory = original
	if settled, err := lock.SettleAppInvocationV1(owner.RunID); err != nil || !settled {
		t.Fatalf("durable retry: settled=%t err=%v", settled, err)
	}
	if _, after := readRunHistoryFixtureV1(t, dir); !bytes.Equal(before, after) {
		t.Fatal("changed history on retry")
	}
}

func TestSettleAppInvocationV1RecoversCapacityAfterInterruptedPrune(t *testing.T) {
	dir, lock := appRunTestLockV1(t)
	var records []RunHistoryRecordV1
	var owners []AppInvocationV1
	for i := range maxRunHistoryRecordsV1 {
		record := runHistoryRecordFixtureV1(t, fmt.Sprintf("run-%016x", i+1), historyTimeV1(i))
		records = append(records, record)
		if i < maxAppInvocationsV1-1 {
			protected := record.Run
			protected.RetentionAt = record.RetentionAt()
			owners = append(owners, protected)
		}
	}
	writeRunHistoryFixtureV1(t, dir, records...)
	owner := settledAppOwnerFixtureV1(t, "run-000000000000ffff")
	commitAppOwnersV1(t, lock, append(owners, owner)...)
	if settled, err := lock.SettleAppInvocationV1(owner.RunID); err != nil || !settled {
		t.Fatalf("settlement at capacity: settled=%t err=%v", settled, err)
	}
	snapshot, err := lock.ReadAppRunSnapshotV1()
	if err != nil || len(snapshot.Queue.AppInvocations) != len(owners) ||
		len(snapshot.History.Records) != maxRunHistoryRecordsV1 || snapshot.History.EvictedCount != "1" {
		t.Fatalf("capacity recovery: %d owners, %d records, evicted %s, %v", len(snapshot.Queue.AppInvocations),
			len(snapshot.History.Records), snapshot.History.EvictedCount, err)
	}
	for i, got := range snapshot.History.Records {
		switch {
		case i == len(records)-1:
			if got.Run.RunID != owner.RunID {
				t.Fatal("missing new projection")
			}
		case i < len(owners):
			if got.Run.RunID != owners[i].RunID || snapshot.Queue.AppInvocations[i].RunID != owners[i].RunID {
				t.Fatal("lost protected owner or projection")
			}
		case got.Run.RunID != records[i+1].Run.RunID:
			t.Fatal("did not evict the oldest eligible record")
		}
	}
}

func TestSettleAppInvocationV1RepairsEveryPublicationPrefix(t *testing.T) {
	for failure := 1; failure <= 3; failure++ {
		t.Run(fmt.Sprintf("write %d", failure), func(t *testing.T) {
			dir, lock := appRunTestLockV1(t)
			owner := settledAppOwnerFixtureV1(t, "run-0000000000000001")
			bystander := createdAppOwnerFixtureV1(t, "run-0000000000000002")
			commitAppOwnersV1(t, lock, owner, bystander)
			originalNow, originalReplace := runHistoryNowV1, replaceAtomicStateFile
			t.Cleanup(func() { runHistoryNowV1, replaceAtomicStateFile = originalNow, originalReplace })
			runHistoryNowV1 = func() time.Time { return time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC) }
			writes := 0
			replaceAtomicStateFile = func(source string, destination string) error {
				if writes++; writes == failure {
					return errors.New("injected publication failure")
				}
				return originalReplace(source, destination)
			}
			if _, err := lock.SettleAppInvocationV1(owner.RunID); err == nil {
				t.Fatal("faulted settlement succeeded")
			}
			replaceAtomicStateFile = originalReplace
			before := deploymentStateDigestV1(t, dir)
			snapshot, err := lock.ReadAppRunSnapshotV1()
			if err != nil || len(snapshot.Queue.AppInvocations) != 2 || len(snapshot.History.Records) != map[int]int{1: 0, 2: 0, 3: 1}[failure] {
				t.Fatalf("faulted snapshot = %#v, %v", snapshot, err)
			}
			if deploymentStateDigestV1(t, dir) != before {
				t.Fatal("read repaired a partial settlement")
			}
			runHistoryNowV1 = func() time.Time { return time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC) }
			if settled, err := lock.SettleAppInvocationV1(owner.RunID); err != nil || !settled {
				t.Fatalf("repair = %t, %v", settled, err)
			}
			history, _ := readRunHistoryFixtureV1(t, dir)
			queue, _, err := lock.ReadLiveRunQueueV1()
			wantTime := map[int]string{1: historyTimeV1(2), 2: historyTimeV1(1), 3: historyTimeV1(1)}[failure]
			if err != nil || len(history.Records) != 1 || history.Records[0].SettledAt != wantTime ||
				history.Records[0].Run.ExitCode != "0" || history.EvictedCount != "0" ||
				len(queue.AppInvocations) != 1 || queue.AppInvocations[0].RunID != bystander.RunID {
				t.Fatalf("repaired history = %#v queue = %#v, %v", history, queue, err)
			}
			if settled, err := lock.SettleAppInvocationV1(owner.RunID); err != nil || settled {
				t.Fatalf("replay after retirement = %t, %v", settled, err)
			}
		})
	}
}

func TestSettleAppInvocationV1RetainsOwnershipUntilProjectionIsSafe(t *testing.T) {
	dir, lock := appRunTestLockV1(t)
	pending := createdAppOwnerFixtureV1(t, "run-0000000000000001")
	conflicting := settledAppOwnerFixtureV1(t, "run-0000000000000002")
	abandoned := createdAppOwnerFixtureV1(t, "run-0000000000000003")
	abandoned.ContainerID = ""
	abandoned.Phase, abandoned.TerminalCause, abandoned.ControlIntent = AppRunPhaseAbandonedV1, AppRunCauseAbandonedUnverifiedV1, AppRunIntentAbandonV1
	abandoned.CleanupState = AppRunCleanupUnknownV1
	commitAppOwnersV1(t, lock, pending, conflicting, abandoned)
	other := runHistoryRecordFixtureV1(t, conflicting.RunID, historyTimeV1(1))
	other.Run.ExitCode = "1"
	writeRunHistoryFixtureV1(t, dir, other)
	for _, id := range []string{pending.RunID, conflicting.RunID} {
		if _, err := lock.SettleAppInvocationV1(id); err == nil {
			t.Fatalf("settled %s", id)
		}
	}
	lease, err := lock.AcquireLiveRunLeaseV1(abandoned.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.abandonForTest(); err != nil {
		t.Fatal(err)
	}
	if settled, err := lock.SettleAppInvocationV1(abandoned.RunID); err != nil || !settled {
		t.Fatalf("abandon settlement = %t, %v", settled, err)
	}
	queue, _, err := lock.ReadLiveRunQueueV1()
	history, _ := readRunHistoryFixtureV1(t, dir)
	if err != nil || len(queue.AppInvocations) != 2 || len(history.Records) != 2 || history.Records[1].AbandonedAt == "" || history.Records[1].SettledAt != "" {
		t.Fatalf("queue = %#v history = %#v, %v", queue, history, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, ".reploy", abandoned.RunID+controlLeaseSuffixV1)); !os.IsNotExist(err) {
		t.Fatalf("retired owner's released lease remains: %v", err)
	}
	if err := pruneRunHistoryPathV1(filepath.Join(dir, ".reploy"), blueprint.RunHistorySettings{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if pruned, _ := readRunHistoryFixtureV1(t, dir); len(pruned.Records) != 1 || pruned.Records[0].Run.RunID != conflicting.RunID || pruned.EvictedCount != "1" {
		t.Fatalf("limit zero kept %#v", pruned)
	}
	if err := os.WriteFile(filepath.Join(dir, ".reploy", runHistoryFilenameV1), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	pending.Phase, pending.TerminalCause, pending.CleanupState = AppRunPhaseStoppedV1, AppRunCauseStoppedV1, AppRunCleanupVerifiedAbsentV1
	if _, err := lock.RecordAppInvocationV1(pending); err != nil {
		t.Fatal(err)
	}
	if _, err := lock.SettleAppInvocationV1(pending.RunID); err == nil {
		t.Fatal("settled over unreadable history")
	}
	if queue, _, err := lock.ReadLiveRunQueueV1(); err != nil || len(queue.AppInvocations) != 2 || queue.AppInvocations[0].RetentionAt != "" {
		t.Fatalf("history read failure changed ownership: %#v, %v", queue.AppInvocations, err)
	}
}

func TestRunHistoryV1RefusesUnreadableOrInvalidFiles(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readRunHistoryPathV1(filepath.Join(file, runHistoryFilenameV1)); err == nil {
		t.Fatal("read history below a regular file")
	}
	missing := filepath.Join(dir, "missing")
	if _, _, err := readRunHistoryPathV1(filepath.Join(missing, runHistoryFilenameV1)); err == nil {
		t.Fatal("read history without a state directory")
	}
	if _, err := os.Lstat(missing); !os.IsNotExist(err) {
		t.Fatalf("history read created the state directory: %v", err)
	}
	if err := writeRunHistoryPathV1(filepath.Join(dir, runHistoryFilenameV1), NewRunHistoryV1()); err == nil {
		t.Fatal("wrote history without its effective clock")
	}
	if _, err := os.Lstat(filepath.Join(dir, runHistoryFilenameV1)); !os.IsNotExist(err) {
		t.Fatalf("invalid history was written: %v", err)
	}
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return
	}
	path := filepath.Join(dir, "unreadable.json")
	if err := os.WriteFile(path, []byte("{}"), 0o000); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readRunHistoryPathV1(path); err == nil {
		t.Fatal("read unreadable history")
	}
}

func TestPruneRunHistoryV1RefusesCorruptQueueAndUnrepresentableClock(t *testing.T) {
	dir, _ := appRunTestLockV1(t)
	writeRunHistoryFixtureV1(t, dir, runHistoryRecordFixtureV1(t, "run-0000000000000001", historyTimeV1(1)))
	state := filepath.Join(dir, ".reploy")
	if err := pruneRunHistoryPathV1(state, blueprint.RunHistorySettings{}, time.Date(30000, 1, 1, 0, 0, 0, 0, time.UTC)); err == nil {
		t.Fatal("pruned with a clock outside canonical RFC3339")
	}
	corruptAppRunStateFileV1(t, dir, liveRunQueueFilenameV1)
	if err := pruneRunHistoryPathV1(state, blueprint.RunHistorySettings{}, time.Now()); err == nil {
		t.Fatal("pruned without knowing protected owners")
	}
	if history, _ := readRunHistoryFixtureV1(t, dir); len(history.Records) != 1 {
		t.Fatal("failed prune evicted history")
	}
}

func TestSetDesiredStateV1HoldsPublicationLockThroughHistoryPrune(t *testing.T) {
	dir := t.TempDir()
	var committed *OperationLock
	var competitor *os.File
	observe := func(phase string, receiver *OperationLock) {
		if err := receiver.RequireHeld(); err != nil {
			t.Fatalf("%s lock: %v", phase, err)
		}
		switch phase {
		case "commit":
			committed = receiver
		case "prune":
			if receiver != committed || competitor != nil {
				t.Fatal("expected one prune under the original publication lock")
			}
			file, err := os.OpenFile(filepath.Join(dir, ".reploy", "operation.lock"), os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			competitor = file
			t.Cleanup(func() { file.Close() })
			if acquired, err := tryLockOperationFile(file); err != nil || acquired {
				t.Fatalf("during prune: competing writer acquired=%v, err=%v", acquired, err)
			}
		default:
			t.Fatalf("unexpected phase %q", phase)
		}
	}
	result, err := setDesiredStateV1(t.Context(), dir, overlayTestDocument(), desiredStateTestPlatform(t, "linux/amd64"),
		overlayTestPackageValidator, nil, "", false, nil, observe)
	if err != nil || result.HistoryPruneError != nil || competitor == nil {
		t.Fatalf("stage error=%v, maintenance=%v, competitor=%v", err, result.HistoryPruneError, competitor)
	}
	if acquired, err := tryLockOperationFile(competitor); err != nil || !acquired {
		t.Fatalf("after return: competing writer acquired=%v, err=%v", acquired, err)
	}
	if err := unlockOperationFile(competitor); err != nil {
		t.Fatal(err)
	}
}

func TestSetDesiredStateV1FailedPublicationSkipsHistoryPrune(t *testing.T) {
	dir := t.TempDir()
	original := replaceAtomicStateFile
	t.Cleanup(func() { replaceAtomicStateFile = original })
	want := errors.New("failed state commit")
	replaceAtomicStateFile = func(src, dst string) error {
		if filepath.Base(dst) == stateFilenameV1 {
			return want
		}
		return original(src, dst)
	}
	_, err := setDesiredStateV1(t.Context(), dir, overlayTestDocument(), desiredStateTestPlatform(t, "linux/amd64"),
		overlayTestPackageValidator, nil, "", false, nil, func(phase string, _ *OperationLock) {
			t.Fatalf("unexpected %s after failed write", phase)
		})
	if !errors.Is(err, want) {
		t.Fatalf("publication error = %v", err)
	}
}

func TestAppRunHistoryRejectsCallerClockAndConflictingSnapshot(t *testing.T) {
	dir, lock := appRunTestLockV1(t)
	owner := settledAppOwnerFixtureV1(t, "run-0000000000000001")
	commitAppOwnersV1(t, lock, owner)
	owner.RetentionAt = historyTimeV1(2)
	if _, err := lock.RecordAppInvocationV1(owner); err == nil {
		t.Error("caller chose the first retention time")
	}
	commitAppOwnersV1(t, lock, owner)
	record := projectRunHistoryRecordV1(owner)
	writeRunHistoryFixtureV1(t, dir, record)
	if _, err := lock.ReadAppRunSnapshotV1(); err != nil {
		t.Fatalf("matching pending projection: %v", err)
	}
	record.Run.ExitCode = "1"
	writeRunHistoryFixtureV1(t, dir, record)
	before := deploymentStateDigestV1(t, dir)
	if _, err := lock.ReadAppRunSnapshotV1(); err == nil {
		t.Error("snapshot accepted conflicting exit facts")
	}
	if _, err := lock.SettleAppInvocationV1(owner.RunID); err == nil {
		t.Error("settled conflicting history")
	}
	if deploymentStateDigestV1(t, dir) != before {
		t.Fatal("conflict changed run state")
	}
}
