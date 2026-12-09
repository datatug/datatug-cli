package api

import (
	"context"
	"errors"
	"fmt"
	json "github.com/datatug/datatug-cli/internal/jsoncompat"
	"io/fs"
	"path/filepath"
	"reflect"
	"time"

	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
	"github.com/gofrs/flock"
)

const (
	maxQualifiedProjectItems = 1000
	maxQualifiedReadBytes    = 4 << 20
)

// unbornBranchHead fences a read of a checked-out branch that has no commit
// yet. Environment state (environmentGitState) resolves such a branch with the
// same marker, so the branch it reports is one these reads accept (#658).
const unbornBranchHead = "unborn"

// currentBranchReadState is localGitState for reads. A branch with no commit
// yet is still the checked-out branch, and reads serve the working tree, so it
// is read like any other branch, fenced by unbornBranchHead: a first commit
// landing during the read changes the head and fails the after-read check.
// Saves keep refusing an unborn branch with dto.ErrInitializationRequired.
func currentBranchReadState(ctx context.Context, projectDir string) (gitState, error) {
	state, err := localGitStateSeam(ctx, projectDir)
	if errors.Is(err, dto.ErrInitializationRequired) && state.branch != "" {
		state.head = unbornBranchHead
		return state, nil
	}
	return state, err
}

// ErrBranchRequired refuses a read of a project in Git that names no branch, or
// an empty one: such a read names the checked-out branch.
var ErrBranchRequired = errors.New("branch is required: name the checked-out branch of a project in Git (GET /datatug/projects/branches returns it as currentBranch); omit branch for a project outside Git")

// withCurrentBranchRead admits only an explicitly selected current branch,
// holds the project API lock, and rejects a read if the branch or HEAD moves.
// The store reads the checkout, so opening a different branch by name would
// return misleading data; unsupported branch selections fail closed.
func withCurrentBranchRead(ctx context.Context, ref dto.ProjectRef, branch string, read func(*qualifiedProjectReader) (any, error)) (any, error) {
	if err := requireLocalReadPrincipal(); err != nil {
		return nil, err
	}
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	if ref.StoreID != LocalStoreID {
		return nil, ErrUnknownStoreID
	}
	if branch == "" {
		return nil, ErrBranchRequired
	}
	projectDir, err := servedProjectDir(ref.ProjectID)
	if err != nil {
		return nil, err
	}
	state, err := currentBranchReadState(ctx, projectDir)
	if err != nil {
		return nil, err
	}
	lock := flock.New(filepath.Join(state.gitDir, "datatug-project-api.lock"))
	locked, err := flockTryLockContextSeam(lock, ctx, 25*time.Millisecond)
	if err != nil {
		return nil, err
	}
	if !locked {
		return nil, context.DeadlineExceeded
	}
	defer func() { _ = lock.Unlock() }()
	state, err = currentBranchReadState(ctx, projectDir)
	if err != nil {
		return nil, err
	}
	if branch != state.branch {
		return nil, fmt.Errorf("%w: selected branch %q is not checked out; local reads require the current branch %q", dto.ErrBranchHeadConflict, branch, state.branch)
	}
	reader, err := openQualifiedProjectReaderSeam(projectDir)
	if err != nil {
		return nil, err
	}
	defer reader.close()
	value, err := read(reader)
	if err != nil {
		return nil, err
	}
	afterRead, err := currentBranchReadState(ctx, projectDir)
	if err != nil || afterRead.branch != state.branch || afterRead.head != state.head {
		return nil, dto.ErrBranchHeadConflict
	}
	body, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(body) > maxQualifiedReadBytes {
		return nil, fmt.Errorf("qualified project read exceeds %d bytes", maxQualifiedReadBytes)
	}
	return value, nil
}

var openQualifiedProjectReaderSeam = openQualifiedProjectReader

// LocalProjectBoards returns board briefs from the selected current branch.
func LocalProjectBoards(ctx context.Context, ref dto.ProjectRef, branch string) ([]datatug.ProjBoardBrief, error) {
	value, err := withCurrentBranchRead(ctx, ref, branch, func(reader *qualifiedProjectReader) (any, error) {
		boards, err := readQualifiedBoards(reader)
		if err != nil {
			return nil, itemsNotLoaded("boards", ref.ProjectID, err)
		}
		archived, err := filestore.ReadProjectArchivedItemsFromRoot(reader.root)
		if err != nil {
			return nil, err
		}
		briefs := make([]datatug.ProjBoardBrief, 0, len(boards))
		for _, board := range boards {
			if archived[datatug.ProjectObjectRef{Kind: "board", ID: board.ID}] {
				continue
			}
			briefs = append(briefs, datatug.ProjBoardBrief{ProjItemBrief: datatug.ProjItemBrief{ID: board.ID, Title: board.Title, Folder: board.Folder, ListOfTags: board.ListOfTags}, Parameters: board.Parameters, RequiredParams: board.RequiredParams})
		}
		return briefs, nil
	})
	if err != nil {
		return nil, err
	}
	return value.([]datatug.ProjBoardBrief), nil
}

// LocalProjectBoard returns a full board from the selected current branch.
func LocalProjectBoard(ctx context.Context, ref dto.ProjectItemRef, branch string) (*datatug.Board, error) {
	value, err := withCurrentBranchRead(ctx, ref.ProjectRef, branch, func(reader *qualifiedProjectReader) (any, error) {
		if err := validateProjectItem(ref.ProjectID, boardIDField, ref.ID); err != nil {
			return nil, err
		}
		board, err := reader.readQualifiedBoard(ref.ID)
		if err != nil {
			return nil, itemNotFound("board", ref.ID, err)
		}
		return board, nil
	})
	if err != nil {
		return nil, err
	}
	return value.(*datatug.Board), nil
}

// LocalProjectCards returns card briefs from the selected current branch.
func LocalProjectCards(ctx context.Context, ref dto.ProjectRef, branch string) ([]datatug.CardBrief, error) {
	value, err := withCurrentBranchRead(ctx, ref, branch, func(reader *qualifiedProjectReader) (any, error) {
		cards, err := readQualifiedCards(reader)
		if err != nil {
			return nil, itemsNotLoaded("cards", ref.ProjectID, err)
		}
		archived, err := filestore.ReadProjectArchivedItemsFromRoot(reader.root)
		if err != nil {
			return nil, err
		}
		briefs := cards.Briefs()
		active := briefs[:0]
		for _, card := range briefs {
			if !archived[datatug.ProjectObjectRef{Kind: "card", ID: card.ID}] {
				active = append(active, card)
			}
		}
		return active, nil
	})
	if err != nil {
		return nil, err
	}
	return value.([]datatug.CardBrief), nil
}

// LocalProjectCard returns a full card from the selected current branch.
func LocalProjectCard(ctx context.Context, ref dto.ProjectItemRef, branch string) (*datatug.Card, error) {
	value, err := withCurrentBranchRead(ctx, ref.ProjectRef, branch, func(reader *qualifiedProjectReader) (any, error) {
		if err := validateCardItem(ref.ProjectID, ref.ID); err != nil {
			return nil, err
		}
		card, err := reader.readQualifiedCard(ref.ID)
		if err != nil {
			return nil, itemNotFound("card", ref.ID, err)
		}
		return card, nil
	})
	if err != nil {
		return nil, err
	}
	return value.(*datatug.Card), nil
}

// LocalProjectEntities returns entity briefs from the selected current branch.
func LocalProjectEntities(ctx context.Context, ref dto.ProjectRef, branch string) ([]datatug.ProjEntityBrief, error) {
	value, err := withCurrentBranchRead(ctx, ref, branch, func(reader *qualifiedProjectReader) (any, error) {
		entities, err := readQualifiedEntities(reader)
		if err != nil {
			return nil, itemsNotLoaded("entities", ref.ProjectID, err)
		}
		archived, err := filestore.ReadProjectArchivedItemsFromRoot(reader.root)
		if err != nil {
			return nil, err
		}
		briefs := make([]datatug.ProjEntityBrief, 0, len(entities))
		for _, entity := range entities {
			if archived[datatug.ProjectObjectRef{Kind: "entity", ID: entity.ID}] {
				continue
			}
			briefs = append(briefs, datatug.ProjEntityBrief{ProjItemBrief: datatug.ProjItemBrief{ID: entity.ID, Title: entity.Title, Folder: entity.Folder, ListOfTags: entity.ListOfTags}})
		}
		return briefs, nil
	})
	if err != nil {
		return nil, err
	}
	return value.([]datatug.ProjEntityBrief), nil
}

// LocalProjectEntity returns a full entity from the selected current branch.
func LocalProjectEntity(ctx context.Context, ref dto.ProjectItemRef, branch string) (json.RawMessage, error) {
	value, err := withCurrentBranchRead(ctx, ref.ProjectRef, branch, func(reader *qualifiedProjectReader) (any, error) {
		if err := validateEntityInput(ref.ProjectID, ref.ID); err != nil {
			return nil, err
		}
		return readQualifiedEntityDocument(reader, ref.ID)
	})
	if err != nil {
		return nil, err
	}
	return value.(json.RawMessage), nil
}

const maxQualifiedEntityDocumentBytes = 256 << 10

// readQualifiedEntityDocument preserves valid web-only entity fields that
// datatug-core's Entity model does not currently represent. It reads only the
// two fixed filestore layouts after the caller's entity ID validation, and
// reconciles dual-layout files before returning a bounded JSON object.
func readQualifiedEntityDocument(reader *qualifiedProjectReader, id string) (json.RawMessage, error) {
	fileName := entityFileName(id)
	nested, nestedErr := readQualifiedOptionalFileLimit(reader, filepath.ToSlash(filepath.Join("entities", id, fileName)), maxQualifiedEntityDocumentBytes)
	flat, flatErr := readQualifiedOptionalFileLimit(reader, filepath.ToSlash(filepath.Join("entities", fileName)), maxQualifiedEntityDocumentBytes)
	if nestedErr != nil && !errors.Is(nestedErr, fs.ErrNotExist) {
		return nil, nestedErr
	}
	if flatErr != nil && !errors.Is(flatErr, fs.ErrNotExist) {
		return nil, flatErr
	}
	if nested == nil && flat == nil {
		return nil, fs.ErrNotExist
	}
	selected := nested
	if selected == nil {
		selected = flat
	}
	var selectedFields map[string]json.RawMessage
	if err := json.Unmarshal(selected, &selectedFields); err != nil || selectedFields == nil {
		return nil, errors.New("entity document is not a JSON object")
	}
	canonicalizeID := false
	if rawID, ok := selectedFields["id"]; ok {
		var storedID string
		if json.Unmarshal(rawID, &storedID) != nil || storedID != id {
			return nil, errors.New("entity document ID does not match the selected entity")
		}
	} else {
		selectedFields["id"], _ = json.Marshal(id)
		canonicalizeID = true
	}
	if nested != nil && flat != nil {
		var flatFields map[string]json.RawMessage
		if json.Unmarshal(flat, &flatFields) != nil || flatFields == nil {
			return nil, errors.New("entity is stored in both layouts with different content")
		}
		if _, ok := flatFields["id"]; !ok {
			flatFields["id"], _ = json.Marshal(id)
		}
		if !sameJSONFields(selectedFields, flatFields) {
			return nil, errors.New("entity is stored in both layouts with different content")
		}
	}
	if !canonicalizeID {
		return json.RawMessage(selected), nil
	}
	body, err := json.Marshal(selectedFields)
	return json.RawMessage(body), err
}

func sameJSONFields(a, b map[string]json.RawMessage) bool {
	var left, right any
	if json.Unmarshal(mustMarshal(a), &left) != nil || json.Unmarshal(mustMarshal(b), &right) != nil {
		return false
	}
	return reflect.DeepEqual(left, right)
}

func mustMarshal(value any) []byte {
	body, _ := json.Marshal(value)
	return body
}

// LocalProjectSummary loads the overview data under a branch and HEAD guard.
func LocalProjectSummary(ctx context.Context, ref dto.ProjectRef, branch string) (*datatug.ProjectSummary, error) {
	value, err := withCurrentBranchRead(ctx, ref, branch, func(reader *qualifiedProjectReader) (any, error) {
		var projectFile datatug.ProjectFile
		_, err := reader.readJSON("datatug-project.json", &projectFile)
		if err != nil {
			return nil, itemNotFound("project", ref.ProjectID, err)
		}
		projectFile.SetID(ref.ProjectID)
		entities, err := readQualifiedEntities(reader)
		if err != nil {
			return nil, itemsNotLoaded("entities", ref.ProjectID, err)
		}
		archived, err := filestore.ReadProjectArchivedItemsFromRoot(reader.root)
		if err != nil {
			return nil, err
		}
		summary := &datatug.ProjectSummary{ProjectFile: projectFile, Entities: make([]*datatug.ProjEntityBrief, 0, len(entities))}
		for _, entity := range entities {
			if archived[datatug.ProjectObjectRef{Kind: "entity", ID: entity.ID}] {
				continue
			}
			summary.Entities = append(summary.Entities, &datatug.ProjEntityBrief{ProjItemBrief: datatug.ProjItemBrief{ID: entity.ID, Title: entity.Title, Folder: entity.Folder, ListOfTags: entity.ListOfTags}})
		}
		return summary, nil
	})
	if err != nil {
		return nil, err
	}
	return value.(*datatug.ProjectSummary), nil
}

// LocalProjectEnvironments exposes safe descriptive fields only. In
// particular, the Environment model's dbServers and connection declarations
// are never serialized by this response.
func LocalProjectEnvironments(ctx context.Context, ref dto.ProjectRef, branch string) ([]LocalEnvironmentBrief, error) {
	if branch == "" {
		return localNonGitProjectEnvironments(ctx, ref)
	}
	value, err := withCurrentBranchRead(ctx, ref, branch, func(reader *qualifiedProjectReader) (any, error) {
		// Only the environment read waits for an environment mutation in progress (and its
		// recovery); other branch reads never take the environment-file lock.
		var briefs []LocalEnvironmentBrief
		err := filestore.ReadEnvironmentFiles(ctx, reader.root.Name(), func(*filestore.EnvironmentFiles) error {
			var e error
			briefs, e = readActiveEnvironmentBriefs(reader)
			return e
		})
		if err != nil {
			return nil, itemsNotLoaded("environments", ref.ProjectID, err)
		}
		return briefs, nil
	})
	if err != nil {
		return nil, err
	}
	return value.([]LocalEnvironmentBrief), nil
}

// LocalEnvironmentBrief contains only browser-safe presentation metadata.
type LocalEnvironmentBrief struct {
	ID           string                        `json:"id"`
	Title        string                        `json:"title,omitempty"`
	Presentation *LocalEnvironmentPresentation `json:"presentation,omitempty"`
}

// LocalEnvironmentPresentation is a deliberately closed projection of the
// presentation fields understood by the web client.
type LocalEnvironmentPresentation struct {
	Label string `json:"label,omitempty"`
	Icon  string `json:"icon,omitempty"`
	Tone  string `json:"tone,omitempty"`
}

const maxEnvironmentDocumentBytes = 256 << 10

func parseEnvironmentPresentation(body []byte) (*LocalEnvironmentPresentation, error) {
	if len(body) == 0 {
		return nil, nil
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(body, &document); err != nil || document == nil {
		return nil, errors.New("environment document is not a JSON object")
	}
	raw, exists := document["presentation"]
	if !exists || string(raw) == "null" {
		return nil, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, errors.New("environment presentation is invalid")
	}
	result := &LocalEnvironmentPresentation{}
	for key, value := range fields {
		var text string
		if json.Unmarshal(value, &text) != nil {
			return nil, errors.New("environment presentation is invalid")
		}
		switch key {
		case "label":
			if len(text) > 256 {
				return nil, errors.New("environment presentation label is too long")
			}
			result.Label = text
		case "icon":
			if !allowedEnvironmentIcon(text) {
				return nil, errors.New("environment presentation icon is unsupported")
			}
			result.Icon = text
		case "tone":
			switch text {
			case "neutral", "primary", "success", "warning", "danger":
				result.Tone = text
			default:
				return nil, errors.New("environment presentation tone is unsupported")
			}
		default:
			return nil, errors.New("environment presentation has an unsupported field")
		}
	}
	return result, nil
}

func allowedEnvironmentIcon(icon string) bool {
	switch icon {
	case "globe-outline", "desktop-outline", "flask-outline", "cloud-outline", "shield-checkmark-outline", "warning-outline":
		return true
	default:
		return false
	}
}
