package commands

import (
	"context"
	"errors"
	"fmt"
	"github.com/datatug/datatug-cli/pkg/agentaccess"
	"io"
	"log"
	"os"
	"strings"
	"time"

	"github.com/datatug/datatug-cli/pkg/accesspolicies"
	"github.com/datatug/datatug-cli/pkg/api"
	"github.com/datatug/datatug-cli/pkg/executionstore"
	"github.com/datatug/datatug-cli/pkg/personalqueries"
	"github.com/datatug/datatug-cli/pkg/pipeallow"
	"github.com/datatug/datatug-cli/pkg/secureread"
	"github.com/datatug/datatug-cli/pkg/server"
	"github.com/datatug/datatug-cli/pkg/server/endpoints"
	"github.com/datatug/datatug-core/pkg/dtconfig"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
	"github.com/pkg/browser"
	"github.com/spf13/cobra"
	"github.com/strongo/buildinfo"
)

const (
	serveSecurityProfileFlag    = "security-profile"
	serveHostFlag               = "host"
	servePortFlag               = "port"
	serveProjectFlag            = "project"
	serveProjectsRootFlag       = "projects-root"
	serveAsFlag                 = "as"
	serveRoleFlag               = "role"
	serveGroupFlag              = "group"
	serveAllowWritesFlag        = "allow-writes"
	serveAllowOpaqueSQLFlag     = "allow-opaque-sql"
	serveAllowLiveConnsFlag     = "allow-live-connections"
	serveHTTPOfflineFlag        = "http-offline"
	serveExecTimeoutFlag        = "exec-timeout"
	serveEvidenceDirFlag        = "evidence-dir"
	serveSnapshotByteCapFlag    = "snapshot-byte-cap"
	serveSnapshotRetentionFlag  = "snapshot-retention"
	serveDetectiveAIProfileFlag = "detective-ai-profile"
	serveIdleTimeoutFlag        = "idle-timeout"
)

// ServeCommand executes serve consoleCommand
//var ServeCommand *flags.Command

const serveOpenBrowserFlag = "open-browser"

// serveFlags holds the values parsed off the `serve` cobra.Command's flags.
// --as/--role/--group fix the principal every policy-enforced read in this
// process runs as (REQ:principal-selection) — see resolveServeSession.
type serveFlags struct {
	securityProfile    string
	policyFiles        []string
	policiesDir        string
	openBrowser        bool
	host               string
	port               int
	projectDir         string
	projectsRoot       string
	as                 string
	roles              []string
	groups             []string
	allowWrites        bool
	allowOpaqueSQL     bool
	allowLiveConns     bool
	allowPipes         []string
	httpOffline        bool
	execTimeout        time.Duration
	evidenceDir        string
	snapshotByteCap    int
	snapshotRetention  time.Duration
	detectiveAIProfile string
	idleTimeout        time.Duration
}

func readServeFlags(cmd *cobra.Command) (serveFlags, error) {
	flags := cmd.Flags()
	var f serveFlags
	var err error
	if f.securityProfile, err = flags.GetString(serveSecurityProfileFlag); err != nil {
		return f, err
	}
	if f.policyFiles, err = flags.GetStringArray(queryPolicyFlag); err != nil {
		return f, err
	}
	if len(f.policyFiles) == 0 {
		f.policyFiles = nil
	}
	if f.policiesDir, err = flags.GetString(queryPoliciesDirFlag); err != nil {
		return f, err
	}
	if f.host, err = flags.GetString(serveHostFlag); err != nil {
		return f, err
	}
	if f.port, err = flags.GetInt(servePortFlag); err != nil {
		return f, err
	}
	if f.openBrowser, err = flags.GetBool(serveOpenBrowserFlag); err != nil {
		return f, err
	}
	if f.projectDir, err = flags.GetString(serveProjectFlag); err != nil {
		return f, err
	}
	if f.projectsRoot, err = flags.GetString(serveProjectsRootFlag); err != nil {
		return f, err
	}
	if f.as, err = flags.GetString(serveAsFlag); err != nil {
		return f, err
	}
	if f.roles, err = flags.GetStringArray(serveRoleFlag); err != nil {
		return f, err
	}
	if f.groups, err = flags.GetStringArray(serveGroupFlag); err != nil {
		return f, err
	}
	if f.allowWrites, err = flags.GetBool(serveAllowWritesFlag); err != nil {
		return f, err
	}
	if f.allowOpaqueSQL, err = flags.GetBool(serveAllowOpaqueSQLFlag); err != nil {
		return f, err
	}
	if f.allowLiveConns, err = flags.GetBool(serveAllowLiveConnsFlag); err != nil {
		return f, err
	}
	if f.allowPipes, err = flags.GetStringArray(pipeallow.FlagName); err != nil {
		return f, err
	}
	if len(f.allowPipes) == 0 {
		f.allowPipes = nil
	}
	if f.httpOffline, err = flags.GetBool(serveHTTPOfflineFlag); err != nil {
		return f, err
	}
	if f.execTimeout, err = flags.GetDuration(serveExecTimeoutFlag); err != nil {
		return f, err
	}
	if f.evidenceDir, err = flags.GetString(serveEvidenceDirFlag); err != nil {
		return f, err
	}
	if f.snapshotByteCap, err = flags.GetInt(serveSnapshotByteCapFlag); err != nil {
		return f, err
	}
	if f.snapshotRetention, err = flags.GetDuration(serveSnapshotRetentionFlag); err != nil {
		return f, err
	}
	if f.detectiveAIProfile, err = flags.GetString(serveDetectiveAIProfileFlag); err != nil {
		return f, err
	}
	if f.idleTimeout, err = flags.GetDuration(serveIdleTimeoutFlag); err != nil {
		return f, err
	}
	return f, nil
}

// resolveServeAddr picks the host/port `datatug serve` binds to: explicit
// flags win, then the optional `server:` section of ~/.datatug.yaml, then
// the localhost:8989 default. config.Server is nil whenever there is no
// config file (a fresh `datatug serve` with no prior `datatug init`/settings)
// or the file has no `server:` section - both must be handled without a nil
// pointer dereference.
func resolveServeAddr(host string, port int, config dtconfig.Settings) (string, int) {
	if config.Server != nil {
		if host == "" {
			host = config.Server.Host
		}
		if port == 0 {
			port = config.Server.Port
		}
	}
	if host == "" {
		host = "localhost"
	}
	if port == 0 {
		port = 8989
	}
	return host, port
}

// resolveServeSession builds the fixed secureread.Session `datatug serve`
// runs its whole process life under (REQ:principal-selection,
// REQ:server-acl-all-reads). Policies come from "<project>/policies/" when
// projectDir is set and that folder exists, else the usual accesspolicies
// default (--policies-dir/$DATATUG_POLICIES_DIR/~/.datatug/policies — same
// resolution `datatug query run` uses).
//
// Per the hub Feature's resolved Open Question ("Should the serving
// principal default to admin when --as is omitted, or should serve refuse
// to start without a principal when a policy set exists? Recommendation:
// default admin only when no policy set exists; otherwise require --as."):
// a policy set with no --as/--role/--group refuses to start; no policy set
// at all runs Unrestricted, defaulting the reported principal to "admin"
// unless the caller named one explicitly.
func resolveServeSession(projectDir string, flags serveFlags) (secureread.Session, error) {
	if flags.securityProfile != "" && flags.securityProfile != secureread.ExactTableReadProfile {
		return secureread.Session{}, errors.New("serve: unsupported security profile")
	}
	bound, declared, bindingErr := secureread.LoadBoundSession(context.Background(), projectDir, secureread.BoundSessionOptions{Required: flags.securityProfile != "", As: flags.as, Roles: flags.roles, Groups: flags.groups, ExtraPolicyFiles: flags.policyFiles, ExtraPoliciesDir: flags.policiesDir})
	if declared {
		if bindingErr != nil {
			return secureread.Session{}, bindingErr
		}
		if flags.allowWrites || flags.allowOpaqueSQL || flags.allowLiveConns || flags.projectsRoot != "" {
			return secureread.Session{}, secureread.ErrSourceBinding
		}
		return bound, nil
	}
	if len(flags.policyFiles) != 0 || flags.policiesDir != "" {
		return secureread.Session{}, errors.New("serve: extra policy flags require the configured source profile")
	}

	policiesDir := accesspolicies.ServePoliciesDir(projectDir)
	hasPrincipal := flags.as != "" || len(flags.roles) > 0 || len(flags.groups) > 0

	_, err := accesspolicies.Load(accesspolicies.LoadOptions{Dir: policiesDir})
	switch {
	case err == nil:
		if !hasPrincipal {
			return secureread.Session{}, errors.New("serve: a policy set was found but no principal was named; pass --as, --role or --group (or remove the policies to run unrestricted)")
		}
		return secureread.NewSession(secureread.SessionOptions{
			As: flags.as, Roles: flags.roles, Groups: flags.groups, PoliciesDir: policiesDir,
		})
	case errors.Is(err, accesspolicies.ErrNoPolicies):
		as := flags.as
		if !hasPrincipal {
			as = "admin"
		}
		return secureread.NewSession(secureread.SessionOptions{
			As: as, Roles: flags.roles, Groups: flags.groups, NoPolicies: true,
		})
	default:
		return secureread.Session{}, fmt.Errorf("serve: load access policies: %w", err)
	}
}

// unrestrictedServeNotice is the startup warning when no policy files were found. It names the
// principal the session really runs as, never the (possibly empty) --as flag.
func unrestrictedServeNotice(session secureread.Session) string {
	id := ""
	if session.Principal != nil {
		id, _ = session.Principal.ID.(string)
	}
	if id == "" {
		id = "(roles/groups only)"
	}
	return "No access policy files found: serving as the unrestricted principal " + id
}

// serveOpenURL and serveStartHTTP are test seams: they default to the real
// browser opener and the real (blocking) HTTP server start.
var (
	serveOpenURL   = browser.OpenURL
	serveStartHTTP = (*server.HttpServer).ServeHTTP
	serveStateDir  = agentaccess.StateDir
	serveWriteKey  = agentaccess.WriteKey
)

func serveCommandAction(cmd *cobra.Command, _ []string) error {
	flags, err := readServeFlags(cmd)
	if err != nil {
		return err
	}

	session, err := resolveServeSession(flags.projectDir, flags)
	if err != nil {
		return Exit(err.Error(), exitCodeUsage)
	}
	endpoints.SetFederatedLabelGuard(serveFederatedLabelGuard(session, log.Writer()))
	var notices []serveNotice
	if session.DatabaseProfile.PolicyFreeReads() && len(session.Policies) == 0 {
		notices = append(notices, serveNotice{warn: true, text: unrestrictedServeNotice(session)})
	} else {
		notices = append(notices, serveNotice{text: fmt.Sprintf("%d access policy document(s) loaded; serving as principal %+v", len(session.Policies), session.Principal)})
	}

	config, err := dtconfig.GetSettings()
	if err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("failed to get DataTug settings: %w", err)
		}
		config = dtconfig.Settings{}
	}
	runtimeSettings, err := loadServeRuntimeSettings()
	if err != nil {
		return fmt.Errorf("failed to read incident store settings: %w", err)
	}

	pathsByID := make(map[string]string)
	if flags.projectDir != "" {
		if strings.Contains(flags.projectDir, ";") {
			return errors.New("serving multiple specified throw a consoleCommand line argument is not supported yet")
		}
		projectFile, err := filestore.LoadProjectFile(flags.projectDir)
		if err != nil {
			return fmt.Errorf("failed to load project file: %w", err)
		}
		pathsByID[projectFile.ID] = flags.projectDir
	} else {
		pathsByID = getProjPathsByID(config)
	}

	allowedPipes, err := serveAllowedPipes(flags.allowPipes, &runtimeSettings)
	if err != nil {
		return Exit(err.Error(), exitCodeUsage)
	}
	// A server bound to a declared source profile runs nothing beyond it: allowed pipes are refused like the other allowances.
	pipesAllowed := len(allowedPipes.All)+len(allowedPipes.Projects) > 0
	if err := session.ValidateBoundServer(pathsByID, flags.allowWrites, flags.allowOpaqueSQL, flags.allowLiveConns || pipesAllowed); err != nil {
		if pipesAllowed && errors.Is(err, secureread.ErrSourceBinding) {
			// The entries may come from the settings file, which the person did not type: say so.
			return fmt.Errorf("%w; a server bound to a declared source profile runs no allowed pipes: start it without --%s and without server.allowPipes in %s",
				err, pipeallow.FlagName, dtconfig.GetConfigFilePath())
		}
		return err
	}
	notices = append(notices, allowedPipesNotice(allowedPipes, pathsByID))
	host, port := resolveServeAddr(flags.host, flags.port, config)

	agentURL, url := serveAgentURLs(bannerAddr(host, flags.host), port)
	webUI, err := prepareServeWebUI(cmd, host, runtimeSettings.Server.UIHost)
	if err != nil {
		return err
	}
	fallbackURL := ""
	if webUI != nil {
		defer func() { _ = webUI.handler.Close() }()
		url, fallbackURL = webUI.links(port)
	}

	// Every route but a preflight and the exchange of a one-time code needs the session token.
	// The secret lives in the state directory (mode 0600) for the CLI's own clients and for
	// `datatug daemon url`, which mints codes from it; the link below carries one.
	secret, err := agentaccess.NewSecret()
	if err == nil {
		err = serveWriteKey(serveStateDir(), port, secret)
	}
	if err != nil {
		return Exit("cannot create the access key of this agent", exitCodeDatabase)
	}
	defer agentaccess.RemoveKey(serveStateDir(), port)
	code, _ := agentaccess.MintCode(secret, time.Now()) // NewSecret just drew from the same source
	if flags.idleTimeout == 0 {
		// A hand-started server prints a link that opens. The daemon (--idle-timeout) writes its
		// output to daemon.log, which never holds a code: `datatug daemon url` mints its links.
		url += "#code=" + code
		if fallbackURL != "" {
			// A code is accepted once: the fallback link carries its own.
			fallbackCode, _ := agentaccess.MintCode(secret, time.Now())
			fallbackURL += "#code=" + fallbackCode
		}
	}

	httpServer := server.NewHttpServer()
	httpServer.IdleTimeout = flags.idleTimeout
	if webUI != nil {
		httpServer.WebUI, httpServer.UIHost = webUI.handler, webUI.host
	}
	caps := api.Capabilities{
		ProjectsRoot:                flags.projectsRoot,
		NativeSessionDetective:      nativeContextFixtureEnabled,
		Access:                      agentaccess.New(secret),
		AllowWrites:                 flags.allowWrites,
		AllowOpaqueSQL:              flags.allowOpaqueSQL,
		AllowLiveConnections:        flags.allowLiveConns,
		AllowPipes:                  allowedPipes,
		HTTPOffline:                 flags.httpOffline,
		ExecTimeout:                 flags.execTimeout,
		IncidentStores:              runtimeSettings.Server.IncidentStores,
		EvidencePrivateDir:          firstNonEmpty(flags.evidenceDir, runtimeSettings.Server.EvidenceDir),
		EvidenceByteCap:             firstNonZero(flags.snapshotByteCap, runtimeSettings.Server.SnapshotByteCap),
		EvidenceRetention:           firstNonZeroDuration(flags.snapshotRetention, runtimeSettings.Server.SnapshotRetention),
		SnapshotPolicies:            runtimeSettings.Server.SnapshotPolicies,
		EnvironmentMetadataPolicies: runtimeSettings.Server.EnvironmentMetadataPolicies,
		EnvironmentPrivateDir:       runtimeSettings.Server.EnvironmentPrivateDir,
		EnvironmentAuthorityID:      runtimeSettings.Server.EnvironmentAuthorityID,
	}
	if flags.detectiveAIProfile != "" {
		if config.AI == nil {
			return Exit("Detective AI profile is not configured", exitCodeUsage)
		}
		profile, ok := config.AI.Profiles[flags.detectiveAIProfile]
		if !ok || strings.TrimSpace(profile.Model) == "" {
			return Exit("Detective AI profile is unknown or has no model", exitCodeUsage)
		}
		caps.DetectiveAIProfile = &profile
	}
	if caps.AllowWrites {
		notices = append(notices, serveNotice{warn: true, text: "--allow-writes: project-mutation routes are enabled"})
	}
	if caps.AllowOpaqueSQL {
		notices = append(notices, serveNotice{warn: true, text: "--allow-opaque-sql: native SQL executes with opaque-privileged provenance (no row/column enforcement)"})
	}
	if caps.AllowLiveConnections {
		notices = append(notices, serveNotice{warn: true, text: "--allow-live-connections: routes that connect to a db server recorded in the project (the list of its databases) connect under the identity of the person who runs this server"})
	}
	if caps.HTTPOffline {
		notices = append(notices, serveNotice{warn: true, text: "--http-offline: every HTTP-typed saved query's live fetch fails as SOURCE_UNAVAILABLE without touching the network"})
	}
	if caps.ExecTimeout > 0 {
		notices = append(notices, serveNotice{text: fmt.Sprintf("--exec-timeout=%s (api-contract.md's 30s ceiling still applies; values above it are clamped down)", caps.ExecTimeout)})
	}
	if caps.EvidencePrivateDir != "" {
		notices = append(notices, serveNotice{text: fmt.Sprintf("Execution snapshot sidecars use %s (default is ~/%s; override with --%s or $%s)", caps.EvidencePrivateDir, executionstore.DefaultDir, serveEvidenceDirFlag, executionstore.DirEnv)})
	}
	banner := serveBanner{
		version:  buildinfo.Get("datatug").Version,
		webUI:    url,
		fallback: fallbackURL,
		api:      agentURL + "/datatug",
		notices:  notices,
		daemon:   flags.idleTimeout > 0,
	}
	if webUI != nil {
		banner.localUI = &serveLocalUI{version: webUI.entry.Version, dir: webUI.entry.Dir, connect: webUI.connect}
		if n := webUI.handler.InlineHandlers; n > 0 {
			banner.notices = append(banner.notices, inlineHandlersNotice(n))
		}
	}
	writeServeBanner(os.Stdout, banner)
	// Founder ruling 2026-09-09: serve never opens a browser by default; it
	// prints the link and opens a browser only with --open-browser.
	if flags.openBrowser {
		if err := serveOpenURL(url); err != nil {
			_, _ = fmt.Printf("failed to open browser with URL=%v: %v\n", url, err)
		}
	}
	// Ctrl+C (or SIGTERM) shuts the server down: the pipeline runs stop, with
	// the processes they started, which a signal to this process alone does
	// not reach. A second signal ends the process as usual.
	interrupt, _, stop := interruptContext(context.Background())
	defer stop()
	httpServer.Interrupt = interrupt
	return serveStartHTTP(&httpServer, pathsByID, host, port, session, caps)
}

// serveAgentURLs returns the plain-HTTP base URL the agent listens on and the
// hosted web UI link that points at it.
//
// Founder direction 2026-09-09: "when we open datatug app we should pass the
// host+path to the server we've started (either localhost or whatever it has
// been configured to use)". The web UI addresses an agent as a store id under
// /store/<id> (datatug-apps routes). A bare host:port id is resolved by the
// UI as a protocol-relative //host:port, which from https://datatug.app becomes
// https://host:port and cannot reach this plain-HTTP server; the
// `http-<host>:<port>` form carries the scheme explicitly, so the id always
// includes the scheme, the resolved host and the resolved port.
// bannerAddr returns the host serveAgentURLs' banner should print for
// resolvedHost (resolveServeAddr's output, what net.Listen actually binds).
// S77 found the banner printing the literal string "localhost" while the
// process actually binds 127.0.0.1 (Go resolves the "localhost" hostname to
// that concrete loopback address before binding, but the pre-bind banner
// never saw the resolved value) — a real CORS-relevant mismatch, not merely
// cosmetic. When the caller never passed --host (explicitHost == ""), the
// default "localhost" is translated to the concrete address net.Listen
// binds it to; any other resolvedHost (an explicit --host, or one resolved
// from ~/.datatug.yaml's server: section) passes through unchanged. When
// --host WAS given explicitly, exactly what the caller typed is printed,
// never silently replaced.
func bannerAddr(resolvedHost, explicitHost string) string {
	if explicitHost != "" {
		return resolvedHost
	}
	if resolvedHost == "localhost" {
		return "127.0.0.1"
	}
	return resolvedHost
}

func serveAgentURLs(host string, port int) (agentURL, webUIURL string) {
	hostPort := fmt.Sprintf("%s:%d", host, port)
	agentURL = "http://" + hostPort
	webUIURL = "https://datatug.app/store/http-" + hostPort
	return agentURL, webUIURL
}

func serveCommandArgs() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Serves HTTP server to provide API for UI",
		Long: "Serves HTTP server to provide API for UI. Default port is 8989.\n\n" +
			"Personal queries: GET /datatug/queries/all_queries?root=personal lists the serving\n" +
			"principal's own queries, stored OUTSIDE the shared project directory (so nothing\n" +
			"personal is ever committed into the project's repo) under $" + personalqueries.DirEnv + "/<project-id>\n" +
			"if that environment variable is set, else ~/" + personalqueries.DefaultBaseDir + "/<project-id>. This\n" +
			"directory is never created by a read; a principal with no personal queries yet just\n" +
			"gets an empty list. Provisional layout (2026-09-11 founder ruling) — may change.",
		RunE: serveCommandAction,
	}
	flags := cmd.Flags()
	flags.String(serveHostFlag, "", "Host to bind the agent HTTP server to (default: localhost, or the server.host setting)")
	flags.Int(servePortFlag, 0, "Port to bind the agent HTTP server to (default: 8989, or the server.port setting)")
	flags.String(serveSecurityProfileFlag, "", "Require the project exact-table-readonly-v1 security profile")
	flags.StringArray(queryPolicyFlag, nil, "Additional mandatory policy file for the configured source profile")
	flags.String(queryPoliciesDirFlag, "", "Additional mandatory policy directory for the configured source profile")
	flags.String(serveProjectFlag, "", "Path to a single DataTug project directory to serve")
	flags.String(serveProjectsRootFlag, "", "Directory containing local projects; enables root-bound project creation with --allow-writes")
	flags.Bool(serveOpenBrowserFlag, false, "Open the web UI in a browser (off by default; the URL is always printed)")
	flags.String(serveAsFlag, "", "Principal user ID to serve as; required when the project has a policies/ set (or $HOME/"+accesspolicies.DefaultDir+")")
	flags.StringArray(serveRoleFlag, nil, "Principal role, repeatable")
	flags.StringArray(serveGroupFlag, nil, "Principal group, repeatable")
	flags.Bool(serveAllowWritesFlag, false, "Enable project-mutation routes (create/save/delete project, query, board, entity, recordset rows); refused by default (api-contract.md: writes need an explicit capability)")
	flags.Bool(serveAllowOpaqueSQLFlag, false, "Allow native SQL execution with opaque-privileged provenance (no row/column enforcement); refused by default (REQ:opaque-sql-limitation)")
	flags.Bool(serveAllowLiveConnsFlag, false, "Allow the routes that connect to a db server recorded in the served project (GET /datatug/dbserver-databases lists the databases of a SQL Server server) to open that connection, under the identity of the person who runs this server; refused with 403 by default")
	flags.StringArray(pipeallow.FlagName, nil, "Allow pipes to run with the permissions their manifests declare in pipeline runs started over HTTP: comma-separated entries, repeatable, each <runtime> ("+strings.Join(pipeallow.Runtimes(), ", ")+") or <runtime>:<path of one pipe folder or script, relative to the project>, e.g. r,python:pipes/score/score.py; none by default; joined with server.allowPipes of the settings file (never read from a project)")
	flags.Bool(serveHTTPOfflineFlag, false, "Make every HTTP-typed saved query's live fetch fail as SOURCE_UNAVAILABLE without touching the network, so an explicit mode:snapshot request is the only way to get rows (offline demos); off by default")
	flags.Duration(serveExecTimeoutFlag, 0, "Per-request execution timeout for exec/run_query (default 10s, api-contract.md's configured upper bound is 30s; values above it are clamped down)")
	flags.String(serveEvidenceDirFlag, "", "Server-private execution snapshot directory (default $"+executionstore.DirEnv+" or ~/"+executionstore.DefaultDir+")")
	flags.Int(serveSnapshotByteCapFlag, 0, "Maximum canonical bytes retained per execution snapshot (default 2 MiB)")
	flags.Duration(serveSnapshotRetentionFlag, 0, "Execution snapshot retention before bytes are expired (default 30 days)")
	flags.String(serveDetectiveAIProfileFlag, "", "Named AI profile for Detective proposals; credentials remain in its configured environment variable")
	flags.Duration(serveIdleTimeoutFlag, 0, "Exit gracefully after this long with no HTTP request (0 serves until stopped); datatug daemon uses 2h")
	addServeWebUIFlags(cmd)
	return cmd
}

// serveFederatedLabelGuard is the label guard a federated saved query served
// by `datatug serve` checks each leaf with: the labels of the project source
// its alias is bound to (pkg/tugqlbind), strict as the served principal's reads
// are, with suggestion warnings written to warn.
func serveFederatedLabelGuard(session secureread.Session, warn io.Writer) func(projectDir string) secureread.FederatedColumnGuard {
	strict := labelStrictness(session)
	return func(projectDir string) secureread.FederatedColumnGuard {
		return federatedLabelGuard(projectDir, strict, warn)
	}
}
