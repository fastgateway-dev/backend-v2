package repository_test

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/repository"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func seedTemplate(t *testing.T, db *gorm.DB, projectID uuid.UUID) uuid.UUID {
	t.Helper()
	id := uuid.New()
	require.NoError(t, db.Exec(`INSERT INTO domain_templates (id, project_id, name, listeners, created_by) SELECT ?, id, ?, '[]', created_by FROM projects WHERE id = ?`, id, "tpl-"+id.String(), projectID).Error)
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM domain_templates WHERE id = ?`, id).Error })
	return id
}

func routeOwner(id uuid.UUID) models.ModuleOwner  { return models.ModuleOwner{RouteID: &id} }
func domainOwner(id uuid.UUID) models.ModuleOwner { return models.ModuleOwner{DomainID: &id} }

func use(template uuid.UUID, owner models.ModuleOwner, file string) *models.DynamicModuleUse {
	return &models.DynamicModuleUse{
		DomainTemplateID: template, RouteID: owner.RouteID, DomainID: owner.DomainID,
		Name: "fg-" + file, URL: "https://example.com/" + file, SHA256: strings.Repeat(file[:1], 64), Registered: true,
	}
}

func TestDynamicModules_Uses(t *testing.T) {
	db := requirePostgres(t)
	repo := repository.NewDynamicModuleRepository(db)
	projectID, _, _, _ := seedProject(t, db)
	tpl, other := seedTemplate(t, db, projectID), seedTemplate(t, db, projectID)
	route, domain := routeOwner(uuid.New()), domainOwner(uuid.New())

	require.NoError(t, repo.AddUse(use(tpl, route, "b")))
	require.NoError(t, repo.AddUse(use(tpl, route, "a")))
	require.NoError(t, repo.AddUse(use(tpl, domain, "a")))
	require.NoError(t, repo.AddUse(use(other, route, "c")))

	registered := func() []models.RegisteredModule {
		got, err := repo.ListRegistered(tpl)
		require.NoError(t, err)
		return got
	}
	a := models.RegisteredModule{Name: "fg-a", URL: "https://example.com/a", SHA256: strings.Repeat("a", 64)}
	b := models.RegisteredModule{Name: "fg-b", URL: "https://example.com/b", SHA256: strings.Repeat("b", 64)}
	assert.Equal(t, []models.RegisteredModule{a, b}, registered(), "one entry per file, by name, for this template only")

	// Adding again never unregisters: a live policy may still name the file.
	again := use(tpl, route, "b")
	again.Registered = false
	require.NoError(t, repo.AddUse(again))
	assert.Equal(t, []models.RegisteredModule{a, b}, registered())
	changed, err := repo.Unregister(tpl, route, "fg-b")
	require.NoError(t, err)
	assert.EqualValues(t, 1, changed)
	assert.Equal(t, []models.RegisteredModule{a}, registered())
	changed, err = repo.Unregister(tpl, route, "fg-b")
	require.NoError(t, err)
	assert.Zero(t, changed, "already done")
	_, err = repo.Unregister(tpl, route, "fg-a")
	require.NoError(t, err)
	assert.Equal(t, []models.RegisteredModule{a}, registered(), "the domain still has it")
	require.NoError(t, repo.AddUse(use(tpl, route, "a")))
	require.NoError(t, repo.AddUse(again))
	require.NoError(t, repo.AddUse(use(tpl, route, "b")))
	assert.Equal(t, []models.RegisteredModule{a, b}, registered(), "adding can register it again")
	_, err = repo.Unregister(tpl, route, "fg-b")
	require.NoError(t, err)
	uses, err := repo.ListUsers(tpl)
	require.NoError(t, err)
	assert.Len(t, uses, 3)

	has, err := repo.HasUses(tpl, route)
	require.NoError(t, err)
	assert.True(t, has)

	n, err := repo.DeleteUses(tpl, route, "fg-a")
	require.NoError(t, err)
	assert.EqualValues(t, 1, n, "only the old file")
	n, err = repo.DeleteUses(tpl, route, "")
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	assert.Equal(t, []models.RegisteredModule{a}, registered(), "the domain still uses it")
	has, err = repo.HasUses(tpl, route)
	require.NoError(t, err)
	assert.False(t, has)
	has, err = repo.HasUses(other, route)
	require.NoError(t, err)
	assert.True(t, has)
}

func TestDynamicModules_UseNeedsOneOwner(t *testing.T) {
	db := requirePostgres(t)
	repo := repository.NewDynamicModuleRepository(db)
	projectID, _, _, _ := seedProject(t, db)
	tpl := seedTemplate(t, db, projectID)
	id := uuid.New()
	assert.Error(t, repo.AddUse(use(tpl, models.ModuleOwner{}, "a")))
	assert.Error(t, repo.AddUse(use(tpl, models.ModuleOwner{RouteID: &id, DomainID: &id}, "a")))
	_, err := repo.DeleteUses(tpl, models.ModuleOwner{}, "")
	assert.Error(t, err, "must not delete the uses of every owner")
}

func TestDynamicModules_Stopped(t *testing.T) {
	db := requirePostgres(t)
	repo := repository.NewDynamicModuleRepository(db)
	projectID, _, _, userID := seedProject(t, db)
	tpl, other := seedTemplate(t, db, projectID), seedTemplate(t, db, projectID)
	sha := strings.Repeat("a", 64)
	require.NoError(t, repo.AddUse(use(tpl, routeOwner(uuid.New()), "a")))

	stop := func() {
		require.NoError(t, repo.Stop(&models.StoppedDynamicModule{DomainTemplateID: tpl, SHA256: sha, StoppedBy: &userID}))
	}
	stop()
	stop() // may be repeated after a failure
	require.NoError(t, repo.SetRegistered(tpl, sha, false))
	for id, want := range map[uuid.UUID]bool{tpl: true, other: false} {
		got, err := repo.IsStopped(id, sha)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	list, err := repo.ListStopped(tpl)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, &userID, list[0].StoppedBy)
	assert.WithinDuration(t, time.Now(), list[0].StoppedAt, time.Minute)
	registered, err := repo.ListRegistered(tpl)
	require.NoError(t, err)
	assert.Empty(t, registered)

	require.NoError(t, repo.Allow(tpl, sha))
	require.NoError(t, repo.SetRegistered(tpl, sha, true))
	got, err := repo.IsStopped(tpl, sha)
	require.NoError(t, err)
	assert.False(t, got)
	registered, err = repo.ListRegistered(tpl)
	require.NoError(t, err)
	assert.Len(t, registered, 1)
}

func TestDynamicModules_RowsFollowTheTemplateNotTheRoute(t *testing.T) {
	db := requirePostgres(t)
	repo := repository.NewDynamicModuleRepository(db)
	projectID, domainID, teamID, userID := seedProject(t, db)
	tpl := seedTemplate(t, db, projectID)
	routeID := seedRoute(t, db, domainID, teamID, userID, "r", nil, nil)
	require.NoError(t, repo.AddUse(use(tpl, routeOwner(routeID), "a")))
	require.NoError(t, repo.Stop(&models.StoppedDynamicModule{DomainTemplateID: tpl, SHA256: strings.Repeat("a", 64)}))

	require.NoError(t, db.Exec(`DELETE FROM routes WHERE id = ?`, routeID).Error)
	uses, err := repo.ListUsers(tpl)
	require.NoError(t, err)
	assert.Len(t, uses, 1, "the file is still on the gateway")

	require.NoError(t, db.Exec(`DELETE FROM domain_templates WHERE id = ?`, tpl).Error)
	uses, err = repo.ListUsers(tpl)
	require.NoError(t, err)
	assert.Empty(t, uses)
}

func TestDynamicModules_ListUsers(t *testing.T) {
	db := requirePostgres(t)
	repo := repository.NewDynamicModuleRepository(db)
	projectID, domainID, teamID, userID := seedProject(t, db)
	tpl := seedTemplate(t, db, projectID)
	routeID := seedRoute(t, db, domainID, teamID, userID, "checkout", nil, nil)
	var domain models.Domain
	require.NoError(t, db.First(&domain, "id = ?", domainID).Error)
	gone := uuid.New()
	require.NoError(t, repo.AddUse(use(tpl, routeOwner(routeID), "a")))
	require.NoError(t, repo.AddUse(use(tpl, domainOwner(domainID), "a")))
	require.NoError(t, repo.AddUse(use(tpl, routeOwner(gone), "a")))

	got, err := repo.ListUsers(tpl)
	require.NoError(t, err)
	file := models.DynamicModuleUser{Name: "fg-a", URL: "https://example.com/a", SHA256: strings.Repeat("a", 64)}
	onRoute, onDomain, ofDeleted := file, file, file
	onRoute.RouteID, onRoute.DomainID, onRoute.OwnerName, onRoute.Namespace = &routeID, &domainID, "checkout", domain.Namespace
	onDomain.DomainID, onDomain.OwnerName, onDomain.Namespace = &domainID, domain.Name, domain.Namespace
	ofDeleted.RouteID = &gone
	assert.ElementsMatch(t, []models.DynamicModuleUser{onRoute, onDomain, ofDeleted}, got)

	require.NoError(t, repo.Stop(&models.StoppedDynamicModule{DomainTemplateID: tpl, SHA256: file.SHA256, StoppedBy: &userID}))
	stopped, err := repo.ListStopped(tpl)
	require.NoError(t, err)
	require.Len(t, stopped, 1)
	assert.Equal(t, "test-user-"+projectID.String(), stopped[0].StoppedByName)
}

func TestDynamicModules_RoutesWithOwnExtensions(t *testing.T) {
	db := requirePostgres(t)
	repo := repository.NewDynamicModuleRepository(db)
	projectID, domainID, teamID, userID := seedProject(t, db)
	lua := models.EnvoyExtensionPolicyConfig{Lua: &models.LuaExtensionConfig{Type: "Inline", Inline: "x"}}
	routes := map[string]uuid.UUID{}
	for _, name := range []string{"waf", "lua", "plain", "empty"} {
		routes[name] = seedRoute(t, db, domainID, teamID, userID, name, nil, nil)
	}
	for name, cfg := range map[string]models.EnvoyExtensionPolicyConfig{"lua": lua, "empty": {}} {
		id := routes[name]
		require.NoError(t, repository.NewEnvoyExtensionPolicyRepository(db).Create(&models.EnvoyExtensionPolicy{RouteID: &id, ProjectID: projectID, Config: cfg}))
	}
	require.NoError(t, repository.NewEnvoyExtensionPolicyRepository(db).Create(&models.EnvoyExtensionPolicy{DomainID: &domainID, ProjectID: projectID, Config: lua}))
	require.NoError(t, repository.NewWafPolicyRepository(db).Create(&models.WafPolicy{RouteID: routes["waf"], ProjectID: projectID, Config: models.WafPolicyConfig{Mode: "block"}}))

	got, err := repo.ListRoutesWithOwnExtensions(domainID)
	require.NoError(t, err)
	assert.Equal(t, []models.RouteRef{{ID: routes["lua"], Name: "lua"}, {ID: routes["waf"], Name: "waf"}}, got)
	got, err = repo.ListRoutesWithOwnExtensions(uuid.New())
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestWithTemplateLock_OneAtATimePerTemplate(t *testing.T) {
	db := requirePostgres(t)
	repo := repository.NewDynamicModuleRepository(db)
	a, b := uuid.New(), uuid.New()
	var inA, maxInA atomic.Int32
	bRan := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			assert.NoError(t, repo.WithTemplateLock(context.Background(), a, func() error {
				n := inA.Add(1)
				for m := maxInA.Load(); n > m && !maxInA.CompareAndSwap(m, n); m = maxInA.Load() {
				}
				<-bRan // another template isn't blocked by this one
				inA.Add(-1)
				return nil
			}))
		})
	}
	require.Eventually(t, func() bool { return inA.Load() == 1 }, 5*time.Second, 5*time.Millisecond)
	require.NoError(t, repo.WithTemplateLock(context.Background(), b, func() error { close(bRan); return nil }))
	wg.Wait()
	assert.EqualValues(t, 1, maxInA.Load())
}

// A waiting deploy must not hold a connection, or the running one could never
// finish its own queries.
func TestWithTemplateLock_WaitingUsesNoConnections(t *testing.T) {
	db := requirePostgres(t)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(3)
	repo := repository.NewDynamicModuleRepository(db)
	tpl := uuid.New()
	var wg sync.WaitGroup
	var done atomic.Int32
	for range 10 {
		wg.Go(func() {
			assert.NoError(t, repo.WithTemplateLock(context.Background(), tpl, func() error {
				time.Sleep(20 * time.Millisecond)
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				done.Add(1)
				return db.WithContext(ctx).Exec("SELECT 1").Error
			}))
		})
	}
	wg.Wait()
	assert.EqualValues(t, 10, done.Load())
}

// Each holder keeps a connection and needs another for its queries, so the
// number of holders has to stay below the size of the pool.
func TestWithTemplateLock_ManyTemplatesLeaveConnections(t *testing.T) {
	db := requirePostgres(t)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(repository.MaxTemplateLocks + 1)
	repo := repository.NewDynamicModuleRepository(db)
	var wg sync.WaitGroup
	for range 3 * repository.MaxTemplateLocks {
		wg.Go(func() {
			assert.NoError(t, repo.WithTemplateLock(context.Background(), uuid.New(), func() error {
				time.Sleep(20 * time.Millisecond)
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				return db.WithContext(ctx).Exec("SELECT 1").Error
			}))
		})
	}
	wg.Wait()
}

func TestWithTemplateLock_GivesUpAndReleases(t *testing.T) {
	db := requirePostgres(t)
	repo := repository.NewDynamicModuleRepository(db)
	repo.SetLockWait(300 * time.Millisecond)
	tpl := uuid.New()
	require.NoError(t, repo.WithTemplateLock(context.Background(), tpl, func() error {
		err := repo.WithTemplateLock(context.Background(), tpl, func() error { t.Error("ran while locked"); return nil })
		assert.ErrorIs(t, err, repository.ErrTemplateBusy)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		assert.ErrorIs(t, repo.WithTemplateLock(ctx, tpl, func() error { return nil }), context.Canceled)
		return nil
	}))

	assert.Panics(t, func() { _ = repo.WithTemplateLock(context.Background(), tpl, func() error { panic("boom") }) })
	ctx, cancel := context.WithCancel(context.Background())
	boom := assert.AnError
	assert.ErrorIs(t, repo.WithTemplateLock(ctx, tpl, func() error { cancel(); return boom }), boom)
	assert.NoError(t, repo.WithTemplateLock(context.Background(), tpl, func() error { return nil }), "free again after a panic and a cancelled request")
}
