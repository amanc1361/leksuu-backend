package config

import "testing"

func TestBackupDirectoryCannotBeServedAsPublicMedia(t *testing.T) {
	for _, dir := range []string{"/data/media", "/data/media/backups", "/data/media/../media/backups"} {
		if err := (Config{Env: "development", MediaDir: "/data/media", DatabaseBackupDir: dir}).Validate(); err == nil {
			t.Fatal("accepted public backup directory", dir)
		}
	}
	if err := (Config{Env: "development", MediaDir: "/data/media", DatabaseBackupDir: "/data/backups"}).Validate(); err != nil {
		t.Fatal(err)
	}
}
