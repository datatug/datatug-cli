package pipelines

import (
	"github.com/openflange/openflange-go/adapter"
	"github.com/openflange/openflange-go/errs"
	"github.com/openflange/openflange-go/manifest"
	"github.com/openflange/openflange-go/pipeline"
)

// DataTug takes permissions from the person who runs a pipeline (`--grant`
// on the command line) or from the operator of a server (its allow-list),
// never from a document of the project. OpenFlange honours `grants:` written
// on the nodes of a pipeline file and in test files; DataTug refuses a
// pipeline file that writes them and replaces the grants of a test case.

// grantsHint says where permissions come from in DataTug.
const grantsHint = "remove `grants` from the node: in DataTug the person who runs a pipeline grants permissions " +
	"(`datatug pipeline run --grant`), and on a server its operator allows pipes (`datatug serve --allow-pipes`)"

// documentGrants lists the nodes of a pipeline file that write grants.
func documentGrants(f *pipeline.File, file string) errs.List {
	var found errs.List
	for _, node := range f.Nodes {
		if node.Grants.IsZero() {
			continue
		}
		found = append(found, errs.New(errs.Permission, "node %q: DataTug takes no grants from a pipeline file", node.ID).
			WithNode(node.ID).WithPath("nodes."+node.ID+".grants").At(file, 0, 0).WithHint("%s", grantsHint))
	}
	return found
}

// compositeGrants lists the grants written in the pipeline file of a
// composite pipe. A pipe that is not a composite, or whose file does not
// load (the compiler reports that), has none.
func compositeGrants(m *manifest.Manifest) errs.List {
	if m == nil || m.Implementation.Type != manifest.ImplPipeline {
		return nil
	}
	path, err := m.ResolvePath(m.Implementation.Path)
	if err != nil {
		return nil
	}
	f, _ := pipeline.Load(path)
	if f == nil {
		return nil
	}
	return documentGrants(f, path)
}

// targetGrants lists the grants written in the pipeline file a test runs:
// a standalone pipeline file, or the file of a composite pipe. A reference
// (a std or a registry pipe) is not a file of the project.
func targetGrants(target string) errs.List {
	kind, path, err := pipeline.Detect(target)
	if err != nil {
		return nil
	}
	if kind == pipeline.TargetPipeline {
		if f, _ := pipeline.Load(path); f != nil {
			return documentGrants(f, path)
		}
		return nil
	}
	m, _ := manifest.Load(path, manifest.LoadOptions{})
	return compositeGrants(m)
}

// nestedGrants lists the grants written in the pipeline files of the
// composite nodes of a plan, at every depth.
func nestedGrants(plan *pipeline.Plan) errs.List {
	var found errs.List
	plan.Walk(func(nodePath string, n *pipeline.Node) {
		if n.Sub == nil {
			return
		}
		for _, e := range compositeGrants(n.Manifest) {
			found = append(found, e.WithNode(nodePath+"/"+e.Node))
		}
	})
	return found
}

// derivedPermissions is what a node needs because of its parameters: the
// path of std:file-source, the URL of std:http-source. A pipe's manifest
// does not declare these.
func derivedPermissions(n *pipeline.Node) manifest.Permissions {
	// A compiled node always has its runtime handle (Spec).
	deriver, ok := n.Impl.(adapter.PermissionDeriver)
	if !ok {
		return manifest.Permissions{}
	}
	return deriver.DerivedPermissions(n.Manifest, n.Spec.Params, n.Spec.BaseDir)
}

// parameterPermissions are the std pipes whose permission follows from a
// parameter and which the runner checks against every grant of the run
// (std 5.7, "dynamic permission requirements"): their manifests declare none.
var parameterPermissions = map[string]bool{"std:file-source": true, "std:file-sink": true, "std:http-source": true}

// derivesPermissions reports whether a pipe is a builtin whose permissions
// follow from its parameters.
func (w *Workspace) derivesPermissions(m *manifest.Manifest) bool {
	if m.Implementation.Type != manifest.ImplBuiltin {
		return false
	}
	if parameterPermissions[m.Implementation.Name] {
		return true
	}
	builtin, found := w.Engine.Registry.Builtin(m.Implementation.Name)
	return found && builtin.Permissions != nil
}

// derivedReason says why a pipe whose permissions follow from its
// parameters does not run with them on a host with an allow-list.
const derivedReason = "its permissions follow from its parameters (a path or an address); it runs with them only where the person who runs the pipeline grants them (`datatug pipeline run --grant`)"
