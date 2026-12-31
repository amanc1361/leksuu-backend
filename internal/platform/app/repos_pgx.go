//go:build pgx

package app

import (
	"context"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	airepo "github.com/leksuu/platform/internal/modules/ai/repo"
	assignmentrepo "github.com/leksuu/platform/internal/modules/assignment/repo"
	authrepo "github.com/leksuu/platform/internal/modules/auth/repo"
	backupstore "github.com/leksuu/platform/internal/modules/backup/store"
	billingrepo "github.com/leksuu/platform/internal/modules/billing/repo"
	classroomrepo "github.com/leksuu/platform/internal/modules/classroom/repo"
	courserepo "github.com/leksuu/platform/internal/modules/course/repo"
	dictrepo "github.com/leksuu/platform/internal/modules/dictionary/repo"
	gamerepo "github.com/leksuu/platform/internal/modules/gamification/repo"
	notificationrepo "github.com/leksuu/platform/internal/modules/notification/repo"
	placementrepo "github.com/leksuu/platform/internal/modules/placement/repo"
	pronrepo "github.com/leksuu/platform/internal/modules/pronunciation/repo"
	recordingrepo "github.com/leksuu/platform/internal/modules/recording/repo"
	settingsrepo "github.com/leksuu/platform/internal/modules/settings/repo"
	shadowrepo "github.com/leksuu/platform/internal/modules/shadowing/repo"
	srsrepo "github.com/leksuu/platform/internal/modules/srs/repo"
	tutorrepo "github.com/leksuu/platform/internal/modules/tutor/repo"
	"github.com/leksuu/platform/internal/platform/config"
)

// buildRepos connects to PostgreSQL and returns pgx-backed repositories.
//
// Pool sizing is deliberate rather than pgx's defaults (MaxConns =
// max(4, NumCPU) undersizes an API whose handlers also wait on AI/media
// work): see config.DBPool for the values and their env overrides. The
// statement timeout is a session runtime parameter of THIS pool only —
// migrations (cmd/migrate) and backups (pg_dump) run on their own
// connections, so long DDL/dumps are never cut by it.
func buildRepos(cfg config.Config) (repositories, func(), error) {
	poolCfg, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return repositories{}, nil, err
	}
	maxConns, minConns, lifetime, idleTime, statementTimeout := cfg.DBPool()
	poolCfg.MaxConns = int32(maxConns)
	poolCfg.MinConns = int32(minConns)
	poolCfg.MaxConnLifetime = lifetime
	// Spread expiries so the whole pool never recycles at once.
	poolCfg.MaxConnLifetimeJitter = 5 * time.Minute
	poolCfg.MaxConnIdleTime = idleTime
	if statementTimeout > 0 {
		if poolCfg.ConnConfig.RuntimeParams == nil {
			poolCfg.ConnConfig.RuntimeParams = map[string]string{}
		}
		poolCfg.ConnConfig.RuntimeParams["statement_timeout"] = strconv.FormatInt(statementTimeout.Milliseconds(), 10)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), poolCfg)
	if err != nil {
		return repositories{}, nil, err
	}
	courses := courserepo.NewPostgresCourseRepo(pool)
	return repositories{
		backups:       backupstore.NewPostgres(pool),
		authUsers:     authrepo.NewPostgresUserRepo(pool),
		authTokens:    authrepo.NewPostgresTokenRepo(pool),
		courses:       courses,
		progress:      courserepo.NewPostgresProgressRepo(pool),
		gamification:  gamerepo.NewPostgresRepo(pool),
		placement:     placementrepo.NewPostgresRepo(pool),
		authoring:     courses, // admin authoring uses the same Postgres content store
		mediaJobs:     courserepo.NewPostgresMediaJobRepo(pool),
		srs:           srsrepo.NewPostgresSRSRepo(pool),
		dict:          dictrepo.NewPostgresDictRepo(pool),
		shadowing:     shadowrepo.NewPostgresShadowRepo(pool),
		billing:       billingrepo.NewPostgresBillingRepo(pool),
		pron:          pronrepo.NewPostgresPronRepo(pool),
		tutor:         tutorrepo.NewPostgresTutorRepo(pool),
		assignment:    assignmentrepo.NewPostgresAssignmentRepo(pool),
		classroom:     classroomrepo.NewPostgresClassRepo(pool),
		recording:     recordingrepo.NewPostgresRepo(pool),
		notification:  notificationrepo.NewPostgresNotificationRepo(pool),
		settings:      settingsrepo.NewPostgresSettingsRepo(pool),
		settingsPlans: settingsrepo.NewPostgresPlanRepo(pool),
		aiUsage:       airepo.NewPostgresUsageRepo(pool),
	}, pool.Close, nil
}
