package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/storage"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
)

// projectSummaryEnvironmentsJSON returns the "environments" of the project
// summary the agent serves (GET project_summary), as JSON.
func projectSummaryEnvironmentsJSON(t *testing.T, projectID string) string {
	t.Helper()
	summary, err := GetProjectSummary(context.Background(), dto.ProjectRef{StoreID: LocalStoreID, ProjectID: projectID})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(summary)
	if err != nil {
		t.Fatal(err)
	}
	var fields struct {
		Environments json.RawMessage `json:"environments"`
	}
	if err = json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	return string(fields.Environments)
}

// TestProjectSummaryListsEnvironmentsWrittenByTheAgent reproduces #659: the
// project summary listed no environments after the agent created some,
// because the project file had no environments summary.
func TestProjectSummaryListsEnvironmentsWrittenByTheAgent(t *testing.T) {
	ctx := context.Background()
	scope, _ := environmentFixture(t)
	root, _ := servedProjectDir("p")
	old := storage.NewDatatugStore
	t.Cleanup(func() { storage.NewDatatugStore = old })
	storage.NewDatatugStore = func(string) (storage.Store, error) {
		return filestore.NewStore("files", map[string]string{"p": root})
	}
	for i, name := range []string{"PROD", "Development"} {
		state, err := LocalEnvironmentState(ctx, scope)
		if err != nil {
			t.Fatal(err)
		}
		op := state.ScopeBinding + fmt.Sprintf(".%08d-1234-4123-8123-123456789abc", i+1)
		if _, err = LocalCreateEnvironment(ctx, dto.CreateEnvironmentRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: state.Scope, IfRevision: state.Revision, OperationID: op}, Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := projectSummaryEnvironmentsJSON(t, "p"), `[{"id":"development","title":"Development"},{"id":"prod","title":"PROD"}]`; got != want {
		t.Fatalf("summary environments %s, want %s", got, want)
	}
	state, err := LocalEnvironmentState(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	order := dto.SaveEnvironmentOrderRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: state.Scope, IfRevision: state.Revision, OperationID: state.ScopeBinding + ".32345678-1234-4123-8123-123456789abc"}, EnvironmentOrder: []string{"prod", "development"}}
	if _, err = LocalSaveEnvironmentOrder(ctx, order); err != nil {
		t.Fatal(err)
	}
	if got, want := projectSummaryEnvironmentsJSON(t, "p"), `[{"id":"prod","title":"PROD"},{"id":"development","title":"Development"}]`; got != want {
		t.Fatalf("summary environments after reorder %s, want %s", got, want)
	}
	body, _ := os.ReadFile(filepath.Join(root, "datatug-project.json"))
	var fields map[string]any
	_ = json.Unmarshal(body, &fields)
	if fields["custom"] == nil {
		t.Fatal("unrelated metadata lost")
	}
}

// TestAddProjectSourceSummarizesTheEnvironmentItMakes covers the store write
// path of #659 (db add, demo install, demo factories): an environment made by
// AddProjectSource is listed by the project file's environments summary.
func TestAddProjectSourceSummarizesTheEnvironmentItMakes(t *testing.T) {
	ctx := context.Background()
	dir, store := sourceProject(t)
	if _, err := AddProjectSource(ctx, store, dir, ProjectSourceRequest{Environment: "local", ID: "shop", SQLitePath: sourceFile(t, "shop.sqlite")}); err != nil {
		t.Fatal(err)
	}
	file, err := filestore.LoadProjectFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if body, _ := json.Marshal(file.Environments); string(body) != `[{"id":"local"}]` {
		t.Fatalf("summary %s", body)
	}
	if err = filestore.CheckProjectEnvironmentsSummary(ctx, dir); err != nil {
		t.Fatal(err)
	}
}
