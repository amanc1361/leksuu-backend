package store

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDumpConnectionRemovesCredentialsFromArguments(t *testing.T) {
	for _, dsn := range []string{"postgres://backup:pa%24%24%40word@database:5432/leksuu?sslmode=require", "postgresql://backup@database/leksuu?password=pa%24%24%40word&sslmode=require"} {
		sanitized, password, err := dumpConnection(dsn)
		if err != nil {
			t.Fatal(err)
		}
		if password != "pa$$@word" || strings.Contains(sanitized, "password") || strings.Contains(sanitized, "pa%24") {
			t.Fatal("credentials leaked into arguments", sanitized)
		}
		if !strings.Contains(sanitized, "sslmode=require") {
			t.Fatal("lost connection settings")
		}
	}
}

func TestPGDumpUsesFullCustomArchiveAndEnvironmentPassword(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "pg_dump")
	script := `#!/bin/sh
for argument in "$@"; do
 case "$argument" in *super-secret*|--table*|--schema*|--exclude*) exit 7;; esac
done
[ "$PGPASSWORD" = 'super-secret' ] || exit 8
[ "$1" = '--format=custom' ] || exit 9
printf 'PGDMP-whole-database'
`
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	dump := PGDump{Binary: binary, DatabaseURL: "postgres://backup:super-secret@database/leksuu?sslmode=require"}
	if !dump.Available() {
		t.Fatal("configured dumper unavailable")
	}
	var output bytes.Buffer
	if err := dump.Dump(context.Background(), &output); err != nil {
		t.Fatal(err)
	}
	if output.String() != "PGDMP-whole-database" {
		t.Fatal("archive changed")
	}
}
