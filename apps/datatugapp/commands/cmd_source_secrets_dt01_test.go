package commands

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/datatug-cli/pkg/dbcopy"
	"github.com/datatug/datatug-cli/pkg/secureread"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// `datatug db <url>` takes a database URL as its argument and prints it back.
func TestDBOpen_NeverPrintsThePassword(t *testing.T) {
	for _, tc := range []struct {
		name string
		arg  string
		want string
	}{
		{"postgres", "postgres://alice:" + sourceSecret + "@db.example.com/shop", "postgres://db.example.com/shop"},
		{"password with an escaped space", "postgres://alice:s3cr3t%20DT01@db.example.com/shop", "postgres://db.example.com/shop"},
		{"mysql with a query password", "mysql://alice@db.example.com/shop?password=" + sourceSecret, "mysql://db.example.com/shop"},
		// Go reads this as host "alice", port 42; it is a password that holds a slash.
		{"password that starts with digits and holds a slash", "postgres://alice:42/" + sourceSecret + "@db.example.com/shop", "postgres://db.example.com/shop"},
		{"upper-case scheme", "POSTGRES://alice:" + sourceSecret + "@db.example.com:5432/shop", "postgres://db.example.com:5432/shop"},
		// Harmless arguments dburl takes are named as they were typed: a file path with no scheme, and the file schemes.
		{"bare relative file", "./chinook.sqlite", "./chinook.sqlite"},
		{"bare file name", "chinook.sqlite", "chinook.sqlite"},
		{"sqlite3 relative file", "sqlite3:./x.db", "sqlite3:./x.db"},
		{"sqlite3 absolute file", "sqlite3:///tmp/a/x.db", "sqlite3:///tmp/a/x.db"},
		{"sqlite file with a token that holds a slash", "sqlite://ab/" + sourceSecret + "@db.example.com/x.db", "sqlite://db.example.com/x.db"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := dbCommand()
			var err error
			out := covDCaptureStdout(t, func() { err = cmd.RunE(cmd, []string{tc.arg}) })
			if err != nil {
				t.Fatal(err)
			}
			assertNoSecret(t, out)
			if strings.Contains(out, "s3cr3t") || strings.Contains(out, "DT01") {
				t.Fatalf("stdout leaks the password: %q", out)
			}
			if out != "Opening database at "+tc.want {
				t.Fatalf("stdout = %q, want the display form %q", out, tc.want)
			}
		})
	}
}

func TestDBOpen_ParseFailureShowsNeitherTheArgumentsNorTheParserText(t *testing.T) {
	for _, arg := range []string{
		"postgres://alice:" + sourceSecret + "@db.example.com:notaport/shop",
		"postgres://alice:" + sourceSecret + " with space@db.example.com/shop",
		"postgres://alice:s3%zzcret" + sourceSecret + "@h/db",
	} {
		cmd := dbCommand()
		var err error
		out := covDCaptureStdout(t, func() { err = cmd.RunE(cmd, []string{arg, "extra-" + sourceSecret}) })
		if err == nil {
			t.Fatalf("%q must fail to parse", arg)
		}
		assertNoSecret(t, out, err.Error())
		if out != "" {
			t.Errorf("stdout = %q, want nothing", out)
		}
		if strings.Contains(err.Error(), "alice") || strings.Contains(err.Error(), "db.example.com") {
			t.Errorf("error %q echoes the argument", err)
		}
	}
}

// Every message `db copy` writes about --from or --to, whichever scheme.
func TestDBCopy_NeverEchoesAPasswordFromEitherSide(t *testing.T) {
	failingServerOpeners(t) // nothing is dialled: the side that is a server source fails with a driver's text that quotes its URL
	t.Setenv("DT01_COPY_PG", "postgres://alice:"+sourceSecret+"@127.0.0.1:1/shop")
	// Both sides must reach Open: the other side is a real, empty SQLite file.
	dir := t.TempDir()
	emptySource := "sqlite://" + filepath.Join(dir, "in.db")
	emptyTarget := "sqlite://" + filepath.Join(dir, "out.db")
	for _, path := range []string{filepath.Join(dir, "in.db"), filepath.Join(dir, "out.db")} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	secretURLs := []string{
		"postgres://alice:" + sourceSecret + "@127.0.0.1:1/shop?sslmode=disable",
		"postgres://alice:42/" + sourceSecret + "@127.0.0.1:1/shop",
		"ingitdb://" + sourceSecret + "@github.com/org/repo",
		"ingitdb://https://" + sourceSecret + "@github.com/org/repo",
		"postgres://alice:" + sourceSecret + "@127.0.0.1:bad/shop",
		"mysql://alice:" + sourceSecret + "@db.example.com/shop",
		"ingitdb://https://alice:" + sourceSecret + "@github.com/org/repo",
		"ingitdb://alice:" + sourceSecret + "@github.com/org/repo",
		"https://alice:" + sourceSecret + "@api.example.com/x",
		"http://alice:" + sourceSecret + "@host/x",
		"http://alice:42/" + sourceSecret + "@host/x",
		"sqlite://alice:" + sourceSecret + "@host/x.db",
		"env:DT01_COPY_PG",
		"env:" + sourceSecret,
	}
	for _, secretURL := range secretURLs {
		for _, side := range []string{"from", "to"} {
			argv := []string{"db", "copy", "--" + side, secretURL}
			if side == "from" {
				argv = append(argv, "--to", emptyTarget)
			} else {
				argv = append(argv, "--from", emptySource)
			}
			stdout, stderr, err := runCopy(t, argv...)
			if err == nil {
				t.Fatalf("%v must fail", argv)
			}
			assertNoSecret(t, stdout.String(), stderr.String(), err.Error())
			if strings.Contains(err.Error(), "s3cr3t") {
				t.Fatalf("%v: error leaks the password: %v", argv, err)
			}
		}
	}
	_, _, err := runCopy(t, "db", "copy", "--from", "postgres://alice:"+sourceSecret+"@127.0.0.1:1/shop", "--to", emptyTarget)
	if err == nil || !strings.Contains(err.Error(), "open --from") {
		t.Fatalf("the failing side should still be named: %v", err)
	}
	// The --to side reaches Open too (the source file exists), and says so.
	stdout, stderr, err := runCopy(t, "db", "copy", "--from", emptySource, "--to", "postgres://alice:"+sourceSecret+"@127.0.0.1:1/shop")
	if err == nil || !strings.Contains(err.Error(), "open --to") {
		t.Fatalf("the --to side should reach Open and be named: %v", err)
	}
	assertNoSecret(t, stdout.String(), stderr.String(), err.Error())
	// A password split by a "/" is refused by Parse, before any open, and the side is named all the same.
	stdout, stderr, err = runCopy(t, "db", "copy", "--from", emptySource, "--to", "postgres://alice:42/"+sourceSecret+"@127.0.0.1:1/shop")
	if err == nil || !strings.Contains(err.Error(), "--to:") {
		t.Fatalf("the --to side should be refused by Parse and be named: %v", err)
	}
	assertNoSecret(t, stdout.String(), stderr.String(), err.Error())
}

// `datatug updateUrlConfig` used to print its own parameters, password included.
// Now retired, it must fail closed without printing or logging any secret.
func TestExecuteSQL_NeverPrintsThePassword(t *testing.T) {
	const password = sourceSecret + ";x y"
	cmd := updateUrlConfigCommandArgs()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{
		"--driver", "sqlite3",
		"--host", "db.example.com",
		"--user", "u",
		"--password", password,
		"--schema", "shop",
		"--consoleCommand-text", "INSERT INTO t VALUES (1)",
	})

	var logged bytes.Buffer
	savedLog := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(savedLog)
	var err error
	capturedStdout := covDCaptureStdout(t, func() { err = cmd.Execute() })
	if err == nil {
		t.Fatal("want the retirement error")
	}
	assertNoSecret(t, capturedStdout, stdout.String(), stderr.String(), logged.String(), err.Error())
	if strings.Contains(capturedStdout+stdout.String()+stderr.String()+logged.String()+err.Error(), "x y") {
		t.Fatalf("the password leaked.\nstdout: %q\nstderr: %q\nlog: %q\nerr: %v", stdout.String(), stderr.String(), logged.String(), err)
	}
}

func TestExecuteSQL_WriteAndDDLNeverEchoInputs(t *testing.T) {
	for _, sqlText := range []string{
		"INSERT INTO secrets VALUES ('" + sourceSecret + "')",
		"DROP TABLE " + sourceSecret,
	} {
		cmd := updateUrlConfigCommandArgs()
		var stdout, stderr bytes.Buffer
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		cmd.SetArgs([]string{
			"--driver", "sqlite3",
			"--password", sourceSecret,
			"--consoleCommand-text", sqlText,
		})
		var logged bytes.Buffer
		savedLog := log.Writer()
		log.SetOutput(&logged)
		err := cmd.Execute()
		log.SetOutput(savedLog)
		if err == nil {
			t.Fatal("want the retirement error")
		}
		assertNoSecret(t, stdout.String(), stderr.String(), err.Error(), logged.String())
		if !strings.Contains(err.Error(), "datatug query run") {
			t.Fatalf("expected replacement command guidance in error: %v", err)
		}
	}
}

// A project directory such as my@proj or @acme/proj worked as an http source
// before credentials were refused in http URLs; every command that builds one
// from a directory must keep working.
func TestRunHTTPSavedQuery_ProjectDirectoryWithAnAtSignStillParses(t *testing.T) {
	orig := runStructuredHTTPQuery
	t.Cleanup(func() { runStructuredHTTPQuery = orig })
	var seenSource string
	runStructuredHTTPQuery = func(_ context.Context, _ *secureread.Executor, sourceURL string, _ dal.Query, _ map[string]any) (secureread.Result, error) {
		seenSource = sourceURL
		return secureread.Result{}, nil
	}
	def := &datatug.QueryDef{}
	def.ID = "web"
	executor := secureread.NewExecutor(secureread.Session{Unrestricted: true})
	for _, dir := range []string{"my@proj", "@acme/proj", "plain-proj"} {
		if _, err := runHTTPSavedQuery(context.Background(), executor, dir, def, nil); err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
		ref, err := dbcopy.Parse(seenSource)
		if err != nil {
			t.Fatalf("%s: the source URL %q must parse: %v", dir, seenSource, err)
		}
		if strings.TrimPrefix(ref.Path, "./") != dir {
			t.Errorf("%s: parsed path %q names another directory", dir, ref.Path)
		}
	}
}

// The chat's saved-query service names its HTTP source from the project
// directory; a relative directory holding an "@" must still give a source URL
// that parses.
func TestChatSavedQueries_HTTPSourceOfAProjectDirectoryWithAnAtSign(t *testing.T) {
	built := covCWriteProject(t, covCQueryFiles("f", "web", "HTTP", "http", "https://example.test/x", ""))
	parent := t.TempDir()
	if err := os.Rename(built, filepath.Join(parent, "my@proj")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(parent)

	orig := runStructuredHTTPQuery
	t.Cleanup(func() { runStructuredHTTPQuery = orig })
	runStructuredHTTPQuery = func(context.Context, *secureread.Executor, string, dal.Query, map[string]any) (secureread.Result, error) {
		return secureread.Result{Columns: []string{"a"}}, nil
	}
	service := covCChatService(t, "my@proj", true)
	result, err := service.RunHTTPWithVariables(context.Background(), "f/web", nil)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := dbcopy.Parse(result.Source)
	if err != nil {
		t.Fatalf("the chat source %q must parse: %v", result.Source, err)
	}
	if ref.Path != "./my@proj" {
		t.Errorf("source path = %q, want ./my@proj", ref.Path)
	}
}
