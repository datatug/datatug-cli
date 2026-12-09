// Package accesspolicies discovers and decodes the DALgo access policies a
// DataTug user keeps on disk, runs a query through them as a secured
// application would, and explains what the policies did to that query.
package accesspolicies

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	json "github.com/datatug/datatug-cli/internal/jsoncompat"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dal-go/dalgo/access"
	"github.com/datatug/datatug-core/pkg/policyscope"
	"gopkg.in/yaml.v3"
)

// DirEnv names the environment variable that overrides the default policies
// directory.
const DirEnv = "DATATUG_POLICIES_DIR"

// DefaultDir is the per-user policies directory relative to the home directory.
const DefaultDir = ".datatug/policies"

// userHomeDir is a seam for testing ResolveDir's fallback without touching
// the real home directory — mirrors pkg/personalqueries's userHomeDir seam.
var userHomeDir = os.UserHomeDir

// ErrNoPolicies is returned by Load when nothing was loaded and the caller did
// not ask to run unrestricted.
var ErrNoPolicies = errors.New("no access policies loaded; pass --no-policies to run unrestricted")

// ResolveDir picks the policies directory: an explicit value first, then
// $DATATUG_POLICIES_DIR, then ~/.datatug/policies. explicit reports whether
// the directory was configured by the caller (and so must exist).
func ResolveDir(flagValue string) (dir string, explicit bool, err error) {
	if flagValue != "" {
		return flagValue, true, nil
	}
	if fromEnv := os.Getenv(DirEnv); fromEnv != "" {
		return fromEnv, true, nil
	}
	home, err := userHomeDir()
	if err != nil {
		return "", false, fmt.Errorf("resolve policies directory: %w", err)
	}
	return filepath.Join(home, filepath.FromSlash(DefaultDir)), false, nil
}

// Loaded is one decoded access document and the file it came from.
type Loaded struct {
	Policy access.Policy
	Source string
	digest [sha256.Size]byte

	// writes is the same document as AuthorizeWrite evaluates it (see
	// prepareProjectWrites). It is nil for a Loaded not built by LoadFile or
	// DecodeLoaded, and AuthorizeWrite refuses every project write under
	// such a policy.
	writes *projectWrites

	// scoped is set for a document whose rules select an environment or an
	// instance (policyscope). Policy then denies every read; ForTarget
	// replaces it with the document as it stands for one instance.
	scoped *scopedDocument
}

// scopedDocument is a policy document with rule selectors, as on disk.
type scopedDocument struct {
	data  []byte
	codec access.Codec
}

// LoadOptions says where policies come from.
type LoadOptions struct {
	// Dir is the --policies-dir value; empty means environment or default.
	Dir string
	// Files are additional --policy documents, appended after the directory.
	Files []string
	// None skips discovery (--no-policies); it conflicts with Files.
	None bool
}

// Load discovers and decodes the caller's policies. A missing default
// directory is empty; a missing explicit one is an error. Nothing loaded is
// ErrNoPolicies unless None is set.
func Load(o LoadOptions) ([]Loaded, error) {
	if o.None {
		if len(o.Files) > 0 {
			return nil, errors.New("--no-policies and --policy are mutually exclusive")
		}
		return nil, nil
	}
	dir, explicit, err := ResolveDir(o.Dir)
	if err != nil {
		return nil, err
	}
	loaded, err := LoadDir(dir)
	if err != nil {
		if explicit && errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("policies directory %s does not exist", dir)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	for _, path := range o.Files {
		item, err := LoadFile(path)
		if err != nil {
			return nil, err
		}
		loaded = append(loaded, item)
	}
	if len(loaded) == 0 {
		return nil, ErrNoPolicies
	}
	return loaded, nil
}

// LoadDir decodes every regular *.yaml, *.yml and *.json file in dir, in file
// name order. A directory that does not exist is reported with fs.ErrNotExist.
func LoadDir(dir string) ([]Loaded, error) {
	return LoadDirWith(dir, nil)
}

// Overlay rewrites one policy document before it is decoded. path is the
// file the document was read from and data its bytes, exactly as on disk. It
// returns the document to decode: data itself when nothing applies.
type Overlay func(path string, data []byte, codec access.Codec) ([]byte, error)

// LoadDirWith is LoadDir with an overlay applied to every document before it
// is decoded; a nil overlay is LoadDir. An overlay error fails the load.
func LoadDirWith(dir string, overlay Overlay) ([]Loaded, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read policies directory %s: %w", dir, err)
	}
	var loaded []Loaded
	for _, entry := range entries {
		if entry.IsDir() || codecFor(entry.Name()) == nil {
			continue
		}
		item, err := loadFileWith(filepath.Join(dir, entry.Name()), overlay)
		if err != nil {
			return nil, err
		}
		loaded = append(loaded, item)
	}
	return loaded, nil
}

// LoadFile decodes one access document; the codec follows the extension.
func LoadFile(path string) (Loaded, error) {
	return loadFileWith(path, nil)
}

func loadFileWith(path string, overlay Overlay) (Loaded, error) {
	codec := codecFor(path)
	if codec == nil {
		return Loaded{}, fmt.Errorf("policy %s: unsupported extension, want .yaml, .yml or .json", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Loaded{}, fmt.Errorf("policy %s: %w", path, err)
	}
	if overlay != nil {
		if data, err = overlay(path, data, codec); err != nil {
			return Loaded{}, fmt.Errorf("policy %s: %w", path, err)
		}
	}
	loaded, err := DecodeLoaded(data, codec, path)
	if err != nil {
		return Loaded{}, fmt.Errorf("policy %s: %w", path, err)
	}
	return loaded, nil
}

// DecodeLoaded decodes one access document held in data, as LoadFile does
// for a file; source is where it came from and is never shown to a client.
// Besides the policy every read runs through, it prepares the document's
// project-write view (prepareProjectWrites): a document that cannot be
// prepared still loads, and AuthorizeWrite refuses project writes under it.
//
// A document whose rules select an environment or an instance
// (policyscope) loads as a policy that denies every read, because the
// instance a read opens is not known here; ForTarget gives the document as
// it stands for one instance. A selector that cannot be applied refuses the
// document.
func DecodeLoaded(data []byte, codec access.Codec, source string) (Loaded, error) {
	scoped, err := policyscope.Scoped(data, codec)
	if errors.Is(err, policyscope.ErrInvalidSelector) || errors.Is(err, policyscope.ErrUnsupportedCodec) {
		return Loaded{}, err
	}
	// Any other error is a document DALgo refuses below with its own message.
	if scoped {
		// DALgo checks every rule now, so a broken rule is refused at load
		// rather than when an instance first selects it.
		all, err := policyscope.Unscoped(data, codec)
		if err == nil {
			_, err = access.DecodePolicy(bytes.NewReader(all), codec, access.WithSource(source))
		}
		if err != nil {
			return Loaded{}, err
		}
		return Loaded{Policy: denyEveryRead(data), Source: source, digest: sha256.Sum256(data),
			writes: &projectWrites{refusal: "the policy selects environments or instances, which a project write does not open"},
			scoped: &scopedDocument{data: data, codec: codec}}, nil
	}
	policy, err := access.DecodePolicy(bytes.NewReader(data), codec, access.WithSource(source))
	if err != nil {
		return Loaded{}, err
	}
	writes := prepareProjectWrites(data, codec)
	return Loaded{Policy: policy, Source: source, digest: sha256.Sum256(data), writes: &writes}, nil
}

// Fingerprint returns a deterministic server-attested identity for the exact
// policy documents in their evaluation order. Loaded policies always contribute,
// including when the compatibility input allows absent policies. The profile
// marker remains distinct because it also carries the legacy raw capability.
func Fingerprint(loaded []Loaded, unrestricted bool, principal *access.Principal) string {
	h := sha256.New()
	if unrestricted {
		_, _ = h.Write([]byte("datatug:unrestricted:v1"))
	} else {
		_, _ = h.Write([]byte("datatug:policies:v1"))
	}
	for _, item := range loaded {
		_, _ = h.Write(item.digest[:])
	}
	identity := struct {
		ID     string   `json:"id"`
		Roles  []string `json:"roles"`
		Groups []string `json:"groups"`
	}{Roles: []string{}, Groups: []string{}}
	if principal != nil {
		identity.ID = fmt.Sprint(principal.ID)
		identity.Roles = append(identity.Roles, principal.Roles...)
		identity.Groups = append(identity.Groups, principal.Groups...)
		sort.Strings(identity.Roles)
		sort.Strings(identity.Groups)
	}
	encoded, _ := json.Marshal(identity)
	_, _ = h.Write([]byte("datatug:principal-scope:v1"))
	_, _ = h.Write(encoded)
	return hex.EncodeToString(h.Sum(nil))
}

// Policies returns the decoded policies in load order.
func Policies(loaded []Loaded) []access.Policy {
	policies := make([]access.Policy, 0, len(loaded))
	for _, item := range loaded {
		policies = append(policies, item.Policy)
	}
	return policies
}

func codecFor(name string) access.Codec {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".yaml", ".yml":
		return access.YAMLCodec{}
	case ".json":
		return access.JSONCodec{}
	}
	return nil
}

// CodecFor is the policy codec a file name's extension selects, or nil when
// the extension is not a policy document's.
func CodecFor(name string) access.Codec { return codecFor(name) }

// ForTarget returns loaded as it stands for a read of t: every document whose
// rules select an environment or an instance is replaced by its projection
// for t (policyscope.Project), and every other document is kept as it is.
// A document that denies every read of t (an unknown instance or kind, or no
// rule left for it), or whose projection cannot be decoded, keeps denying
// every read.
func ForTarget(loaded []Loaded, t policyscope.Target) []Loaded {
	out := make([]Loaded, len(loaded))
	for i, item := range loaded {
		out[i] = item
		if item.scoped == nil {
			continue
		}
		projected, err := policyscope.Project(item.scoped.data, item.scoped.codec, t)
		if err != nil {
			continue
		}
		if decoded, err := DecodeLoaded(projected, item.scoped.codec, item.Source); err == nil {
			// A projection decides reads only: project writes stay refused.
			decoded.writes = item.writes
			out[i] = decoded
		}
	}
	return out
}

// Scoped reports whether item's rules select an environment or an instance.
func (item Loaded) Scoped() bool { return item.scoped != nil }

// denyEveryRead is the policy a selector document stands for when the
// instance a read opens is not known: a default-deny policy with no rule,
// named as the document is.
func denyEveryRead(data []byte) access.Policy {
	var document struct {
		Metadata struct {
			Name string `yaml:"name"`
		} `yaml:"metadata"`
	}
	_ = yaml.Unmarshal(data, &document) // JSON is YAML; a broken name falls back below
	name := document.Metadata.Name
	if name == "" {
		name = "policy"
	}
	return access.MustPolicy(name)
}
