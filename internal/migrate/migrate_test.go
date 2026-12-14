package migrate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestStatementsSplitOnSemicolons(t *testing.T) {
	m := Migration{Source: `-- +micrate Up
CREATE TABLE one (id int);
CREATE TABLE two (id int);

-- +micrate Down
DROP TABLE one;
`}
	up := m.Statements(true)
	if len(up) != 2 {
		t.Fatalf("expected 2 up statements, got %d: %#v", len(up), up)
	}
	if !strings.Contains(up[0], "CREATE TABLE one") || strings.Contains(up[0], "CREATE TABLE two") {
		t.Errorf("first statement wrong: %q", up[0])
	}
	if !strings.Contains(up[1], "CREATE TABLE two") {
		t.Errorf("second statement wrong: %q", up[1])
	}

	down := m.Statements(false)
	if len(down) != 1 || !strings.Contains(down[0], "DROP TABLE one") {
		t.Errorf("down statements wrong: %#v", down)
	}
}

func TestStatementsSemicolonBeforeComment(t *testing.T) {
	m := Migration{Source: `-- +micrate Up
CREATE TABLE t (id int); -- trailing comment
`}
	stmts := m.Statements(true)
	if len(stmts) != 1 {
		t.Fatalf("expected 1 statement, got %d: %#v", len(stmts), stmts)
	}
}

func TestStatementsNoFalseEndInsideComment(t *testing.T) {
	// A semicolon inside a -- comment must not terminate the statement.
	m := Migration{Source: `-- +micrate Up
-- comment with semicolon; in it
CREATE TABLE t (id int);
`}
	stmts := m.Statements(true)
	if len(stmts) != 1 {
		t.Fatalf("expected 1 statement, got %d: %#v", len(stmts), stmts)
	}
	if !strings.Contains(stmts[0], "CREATE TABLE") {
		t.Errorf("statement missing CREATE TABLE: %q", stmts[0])
	}
}

func TestStatementBeginEndKeepsBlockWhole(t *testing.T) {
	m := Migration{Source: `-- +micrate Up
-- +micrate StatementBegin
CREATE OR REPLACE FUNCTION f() RETURNS trigger AS $$
BEGIN
  NEW.updated_at = now();
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +micrate StatementEnd
CREATE TRIGGER trg BEFORE UPDATE ON t FOR EACH ROW EXECUTE FUNCTION f();
`}
	stmts := m.Statements(true)
	if len(stmts) != 2 {
		t.Fatalf("expected 2 statements, got %d: %#v", len(stmts), stmts)
	}
	for _, want := range []string{"NEW.updated_at = now();", "RETURN NEW;", "END;"} {
		if !strings.Contains(stmts[0], want) {
			t.Errorf("function block missing %q: %q", want, stmts[0])
		}
	}
	if !strings.Contains(stmts[1], "CREATE TRIGGER") {
		t.Errorf("trigger statement wrong: %q", stmts[1])
	}
}

func TestStatementBeginEndRespectsDirection(t *testing.T) {
	// Blocks in the inactive direction must be ignored entirely.
	m := Migration{Source: `-- +micrate Up
SELECT 1;
-- +micrate Down
-- +micrate StatementBegin
SELECT 2;
SELECT 3;
-- +micrate StatementEnd
`}
	up := m.Statements(true)
	if len(up) != 1 || !strings.Contains(up[0], "SELECT 1") {
		t.Fatalf("up wrong: %#v", up)
	}
	down := m.Statements(false)
	if len(down) != 1 || !strings.Contains(down[0], "SELECT 2") || !strings.Contains(down[0], "SELECT 3") {
		t.Fatalf("down wrong: %#v", down)
	}
}

func TestStatementsMultilineStatement(t *testing.T) {
	m := Migration{Source: `-- +micrate Up
CREATE TABLE t (
  id int,
  name text
);
`}
	stmts := m.Statements(true)
	if len(stmts) != 1 {
		t.Fatalf("expected 1 statement, got %d: %#v", len(stmts), stmts)
	}
	if !strings.Contains(stmts[0], "name text") {
		t.Errorf("multiline statement truncated: %q", stmts[0])
	}
}

func TestLoadOrdersByVersion(t *testing.T) {
	fsys := fstest.MapFS{
		"20260102000000_second.sql": {Data: []byte("-- +micrate Up\nSELECT 2;\n")},
		"20260101000000_first.sql":  {Data: []byte("-- +micrate Up\nSELECT 1;\n")},
		"README.md":                 {Data: []byte("not a migration")},
		"noversion.sql":             {Data: []byte("-- +micrate Up\n")},
	}
	migrations, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if len(migrations) != 2 {
		t.Fatalf("expected 2 migrations, got %d", len(migrations))
	}
	if migrations[0].Version != 20260101000000 || migrations[1].Version != 20260102000000 {
		t.Errorf("wrong order: %d, %d", migrations[0].Version, migrations[1].Version)
	}
}

// TestRealMigrationsParse exercises the splitter against the copied Crystal
// migrations: every file must parse into non-empty Up statements. No Postgres
// required.
func TestRealMigrationsParse(t *testing.T) {
	dir := filepath.Join("..", "..", "db", "migrations")
	if _, err := os.Stat(dir); err != nil {
		t.Skipf("no db/migrations checkout: %v", err)
	}
	migrations, err := Load(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(migrations) == 0 {
		t.Fatal("no migrations loaded")
	}
	for _, m := range migrations {
		up := m.Statements(true)
		if len(up) == 0 {
			t.Errorf("%s: no Up statements", m.Name)
			continue
		}
		for i, stmt := range up {
			if strings.TrimSpace(stmt) == "" {
				t.Errorf("%s: statement %d is empty", m.Name, i)
			}
		}
		// Every copied migration has a Down section.
		if len(m.Statements(false)) == 0 {
			t.Errorf("%s: no Down statements", m.Name)
		}
	}
}
