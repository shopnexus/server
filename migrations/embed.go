// Package migrations holds the schema as numbered SQL files. A file that has
// run anywhere is never edited; fix mistakes with a new file.
//
// The files here expand the schema and run before a new server starts, so
// the version before it must still work on the result. The files in
// contract/ drop what the code no longer uses; a server applies one once no
// live process's binary lacks it.
package migrations

import (
	"embed"
	"io/fs"
)

// FS holds the expand files.
//
//go:embed *.sql
var FS embed.FS

//go:embed all:contract
var contract embed.FS

// ContractFS holds the contract files.
var ContractFS = mustSub(contract, "contract")

func mustSub(fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(err)
	}
	return sub
}
