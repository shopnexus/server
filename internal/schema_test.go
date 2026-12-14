package internal

import (
	"context"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// sharedSchemas any module may name: reference data, and platform's events,
// stream and audit tables that every module writes in its own transactions.
var sharedSchemas = map[string]bool{"region": true, "platform": true}

// schemaFree are packages that reach any table: dev tools.
var schemaFree = map[string]bool{"seedpack": true}

var (
	sqlish     = regexp.MustCompile(`\b(SELECT|INSERT INTO|UPDATE|DELETE FROM|JOIN)\b`)
	tableAfter = regexp.MustCompile(`\b(?:FROM|JOIN|INTO|UPDATE|TABLE|REFERENCES)\s+([a-z_][a-z0-9_]*)\b([.(]?)`)
	qualified  = regexp.MustCompile(`(^|[^.a-z0-9_])([a-z_][a-z0-9_]*)\.([a-z_][a-z0-9_]*)\b`)
)

// A module's SQL names its own schema's relations, and another module's
// only through the views that module keeps for it. Every table is named
// with its schema.
func TestSQLStaysInItsSchema(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	kind := map[string]string{} // schema.name → relkind
	schemas := map[string]bool{}
	bare := map[string]bool{}
	rows, err := db.Query(context.Background(), `SELECT n.nspname, c.relname, c.relkind::text
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'v', 'p', 'S') AND n.nspname NOT IN ('public', 'pg_catalog', 'information_schema', 'paradedb', 'pdb')
  AND n.nspname NOT LIKE 'pg_%'
UNION ALL
SELECT n.nspname, p.proname, 'f' FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
WHERE n.nspname NOT IN ('public', 'pg_catalog', 'information_schema', 'paradedb', 'pdb') AND n.nspname NOT LIKE 'pg_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var s, n, k string
	if _, err = pgx.ForEachRow(rows, []any{&s, &n, &k}, func() error {
		kind[s+"."+n] = k
		schemas[s] = true
		if k != "S" && k != "f" {
			bare[n] = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	mods, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range mods {
		if !m.IsDir() || schemaFree[m.Name()] {
			continue
		}
		own := m.Name()
		err := filepath.WalkDir(own, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
				strings.Contains(path, "test/") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, lit := range stringLiterals(src) {
				if !sqlish.MatchString(lit) {
					continue
				}
				for _, q := range qualified.FindAllStringSubmatch(lit, -1) {
					schema, name := q[2], q[3]
					if !schemas[schema] {
						continue
					}
					k, ok := kind[schema+"."+name]
					switch {
					case !ok:
						t.Errorf("%s names %s.%s, which does not exist", path, schema, name)
					case schema != own && !sharedSchemas[schema] && k != "v":
						t.Errorf("%s reads %s.%s of module %s; read a view that %s keeps", path, schema, name, schema, schema)
					default:
					}
				}
				for _, w := range tableAfter.FindAllStringSubmatch(lit, -1) {
					if bare[w[1]] && w[2] == "" {
						t.Errorf("%s names table %s without its schema", path, w[1])
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func stringLiterals(src []byte) []string {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var s scanner.Scanner
	s.Init(file, src, nil, 0)
	var out []string
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			return out
		}
		if tok == token.STRING {
			out = append(out, lit[1:len(lit)-1])
		}
	}
}
