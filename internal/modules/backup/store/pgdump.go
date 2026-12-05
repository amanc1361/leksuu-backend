package store

import (
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

// PGDump writes all schemas, tables, sequences, functions, privileges and large
// objects in a consistent PostgreSQL custom archive. It never uses shell input,
// table filters, application serializers, or a public object-storage bucket.
type PGDump struct {
	Binary      string
	DatabaseURL string
}

func (p PGDump) Available() bool {
	_, err := exec.LookPath(p.Binary)
	_, _, dsnErr := dumpConnection(p.DatabaseURL)
	return err == nil && dsnErr == nil
}

func dumpConnection(dsn string) (string, string, error) {
	u, err := url.Parse(dsn)
	if err != nil || u == nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return "", "", errors.New("a PostgreSQL connection URI is required")
	}
	password := ""
	if u.User != nil {
		password, _ = u.User.Password()
		u.User = url.User(u.User.Username())
	}
	query := u.Query()
	if value, ok := query["password"]; ok && len(value) > 0 {
		password = value[len(value)-1]
	}
	query.Del("password")
	u.RawQuery = query.Encode()
	return u.String(), password, nil
}

func (p PGDump) Dump(ctx context.Context, target io.Writer) error {
	dsn, password, err := dumpConnection(p.DatabaseURL)
	if err != nil {
		return err
	}
	command := exec.CommandContext(ctx, p.Binary, "--format=custom", "--compress=6", "--no-password", "--dbname="+dsn)
	// The password is never placed in arguments, filenames, metadata or output.
	env := []string{}
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "PGPASSWORD=") {
			env = append(env, value)
		}
	}
	command.Env = append(env, "PGPASSWORD="+password)
	command.WaitDelay = 5 * time.Second
	command.Stdout = target
	command.Stderr = io.Discard // pg_dump failures can contain private server details.
	return command.Run()
}
