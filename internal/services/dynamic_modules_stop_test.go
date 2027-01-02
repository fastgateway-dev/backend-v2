package services_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// place tells the fixture where an owner lives.
func (f *modulesFixture) place(o models.ModuleOwner, name string, domain uuid.UUID) models.ModuleOwner {
	f.repo.places[ownerID(o)] = modulePlace{name: name, domain: domain, namespace: "ns-" + name}
	return o
}

func ownerID(o models.ModuleOwner) uuid.UUID {
	if o.RouteID != nil {
		return *o.RouteID
	}
	return *o.DomainID
}

func sum(c string) string { return strings.Repeat(c, 64) }

// stopFixture has file a on a route and on a domain, and file b on a route.
func stopFixture(t *testing.T) (f *modulesFixture, route models.ModuleOwner) {
	f = newModulesFixture(t)
	route = f.place(owner(), "r1", uuid.New())
	dom := uuid.New()
	onDomain := f.place(models.ModuleOwner{DomainID: &dom}, "d1", dom)
	other := f.place(owner(), "r2", uuid.New())
	require.NoError(t, f.deploy(route, file("a"), nil))
	require.NoError(t, f.deploy(onDomain, file("a"), nil))
	require.NoError(t, f.deploy(other, file("b"), nil))
	f.take()
	return f, route
}

func (f *modulesFixture) stop(c string) error {
	_, err := f.Stop(context.Background(), f.template.ID, sum(c), uuid.New())
	return err
}

func (f *modulesFixture) allow(c string) error {
	_, err := f.Allow(context.Background(), f.template.ID, sum(c))
	return err
}

func TestStop_PoliciesBeforeRegistration(t *testing.T) {
	f, route := stopFixture(t)
	urls, err := f.Stop(context.Background(), f.template.ID, sum("a"), uuid.New())
	require.NoError(t, err)
	assert.Equal(t, []string{"https://example.com/a.so"}, urls)
	assert.Equal(t, []string{"lock", "stop a", "policies ns-d1 stopped=true", "policies ns-r1 stopped=true", "registered=false a", "envoyproxy [b]", "unlock"}, f.take())

	// A pending change or a rollback with the same file stays stopped.
	require.NoError(t, f.deploy(route, file("a"), nil))
	assert.Equal(t, []string{"lock", "add a", "apply stopped=true", "unlock"}, f.take())

	require.NoError(t, f.stop("a"), "stopping twice is fine")
}

func TestAllow_RegistrationBeforePolicies(t *testing.T) {
	f, route := stopFixture(t)
	require.NoError(t, f.stop("a"))
	f.take()
	require.NoError(t, f.allow("a"))
	assert.Equal(t, []string{"lock", "envoyproxy [a b]", "registered=true a", "policies ns-d1 stopped=false", "policies ns-r1 stopped=false", "allow a", "unlock"}, f.take())
	require.NoError(t, f.deploy(route, file("a"), nil))
	assert.Contains(t, f.take(), "apply stopped=false")
}

func TestStop_SameFileUnderTwoURLs(t *testing.T) {
	f, _ := stopFixture(t)
	mirror := file("a")
	mirror.URL = "https://mirror.example.com/a.so"
	require.NoError(t, f.deploy(f.place(owner(), "r3", uuid.New()), mirror, nil))
	f.take()
	urls, err := f.Stop(context.Background(), f.template.ID, sum("a"), uuid.New())
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"https://example.com/a.so", mirror.URL}, urls)
	log := f.take()
	assert.Contains(t, log, "policies ns-r3 stopped=true")
	assert.Contains(t, log, "envoyproxy [b]")
	require.NoError(t, f.allow("a"))
	assert.Contains(t, f.take(), "envoyproxy [a a b]")
}

func TestStop_PolicyFails(t *testing.T) {
	f, _ := stopFixture(t)
	refused := errors.New("refused")
	f.policies.fail["ns-d1"] = refused
	err := f.stop("a")
	var failed *services.PoliciesFailedError
	require.ErrorAs(t, err, &failed)
	require.ErrorIs(t, err, refused)
	assert.Equal(t, []string{"ns-d1/policy"}, failed.Policies)
	log := f.take()
	assert.Contains(t, log, "policies ns-r1 stopped=true", "the other policies are still done")
	assert.NotContains(t, strings.Join(log, ","), "envoyproxy", "a live policy still names the file")

	delete(f.policies.fail, "ns-d1")
	require.NoError(t, f.stop("a"))
	assert.Contains(t, f.take(), "envoyproxy [b]")
}

func TestAllow_Failures(t *testing.T) {
	t.Run("registration", func(t *testing.T) {
		f, _ := stopFixture(t)
		require.NoError(t, f.stop("a"))
		f.take()
		f.cluster.fail[f.cluster.n+1] = assert.AnError
		require.ErrorIs(t, f.allow("a"), services.ErrGatewayNotUpdated)
		assert.Equal(t, []string{"lock", "envoyproxy [a b]", "unlock"}, f.take(), "no policy may name a file that isn't registered")
	})
	t.Run("policy", func(t *testing.T) {
		f, _ := stopFixture(t)
		require.NoError(t, f.stop("a"))
		f.take()
		f.policies.fail["ns-d1"] = assert.AnError
		var failed *services.PoliciesFailedError
		require.ErrorAs(t, f.allow("a"), &failed)
		assert.NotContains(t, f.take(), "allow a", "still shown as stopped, so it can be tried again")
		delete(f.policies.fail, "ns-d1")
		require.NoError(t, f.allow("a"))
	})
	t.Run("no room", func(t *testing.T) {
		f, _ := stopFixture(t)
		require.NoError(t, f.stop("a"))
		for _, c := range strings.Split("c d e f g h i j k l m n o p q", " ") {
			require.NoError(t, f.deploy(owner(), file(c), nil))
		}
		f.take()
		require.ErrorIs(t, f.allow("a"), services.ErrTooManyModules)
		assert.Equal(t, []string{"lock", "unlock"}, f.take())
	})
}

func TestStopAndAllow_UnknownFile(t *testing.T) {
	f, route := stopFixture(t)
	require.ErrorIs(t, f.stop("c"), services.ErrModuleNotFound)
	require.ErrorIs(t, f.allow("a"), services.ErrModuleNotFound, "it isn't stopped")
	assert.Equal(t, []string{"lock", "unlock", "lock", "unlock"}, f.take())

	// Nobody uses b once it is stopped and its route moved on. It can still be
	// allowed again, which then only forgets the stop.
	_ = route
	require.NoError(t, f.stop("b"))
	f.repo.uses = slices.DeleteFunc(f.repo.uses, func(u models.DynamicModuleUse) bool { return u.SHA256 == sum("b") })
	f.take()
	require.NoError(t, f.allow("b"))
	assert.Equal(t, []string{"lock", "allow b", "unlock"}, f.take())
}

func TestListTemplateModules(t *testing.T) {
	f, route := stopFixture(t)
	require.NoError(t, f.stop("a"))
	f.repo.stopped = append(f.repo.stopped, models.StoppedDynamicModule{SHA256: sum("z"), StoppedByName: "sam"})
	got, err := f.List(f.template.ID)
	require.NoError(t, err)
	require.Len(t, got, 3)

	a := got[0]
	assert.Equal(t, "https://example.com/a.so", a.URL)
	assert.True(t, a.Stopped)
	assert.NotNil(t, a.StoppedAt)
	require.Len(t, a.Routes, 1)
	require.Len(t, a.Domains, 1)
	assert.Equal(t, services.ModuleUser{ID: *route.RouteID, DomainID: f.repo.places[*route.RouteID].domain, Name: "r1"}, a.Routes[0])
	assert.Equal(t, "d1", a.Domains[0].Name)
	assert.Equal(t, a.Domains[0].ID, a.Domains[0].DomainID)

	assert.False(t, got[1].Stopped)
	assert.Nil(t, got[1].StoppedAt)
	assert.NotNil(t, got[1].Domains, "an empty list, not null, in JSON")

	z := got[2]
	assert.Equal(t, sum("z"), z.SHA256, "stopped and no longer used: it can still be allowed again")
	assert.Equal(t, "sam", z.StoppedBy)
	assert.Empty(t, z.URL)
}

// Stop could not change the route's policy, so that one still names the file.
// A deploy that fails as well must not take the file off the gateway's list.
func TestStop_PolicyFailsThenDeployFails(t *testing.T) {
	f, route := stopFixture(t)
	f.policies.fail["ns-r1"] = assert.AnError
	require.Error(t, f.stop("a"))
	require.ErrorIs(t, f.deploy(route, file("a"), assert.AnError), assert.AnError)
	f.take()
	require.NoError(t, f.deploy(owner(), file("c"), nil))
	assert.Contains(t, f.take(), "envoyproxy [a b c]")

	// Once the deploy works, no policy of the route names it.
	require.NoError(t, f.deploy(route, file("a"), nil))
	f.take()
	delete(f.policies.fail, "ns-r1")
	require.NoError(t, f.stop("a"), "trying again finishes the stop")
	require.NoError(t, f.deploy(owner(), file("d"), nil))
	assert.Contains(t, f.take(), "envoyproxy [b c d]")
}

// Only the owner's own use is taken off after its deploy.
func TestDeployStoppedFile_UnregistersAfterApply(t *testing.T) {
	f := newModulesFixture(t)
	route := f.place(owner(), "r1", uuid.New())
	require.NoError(t, f.deploy(route, file("a"), nil))
	f.policies.fail["ns-r1"] = assert.AnError
	require.Error(t, f.stop("a"))
	f.take()
	require.NoError(t, f.deploy(route, file("a"), nil))
	assert.Equal(t, []string{"lock", "add a", "apply stopped=true", "unregister a", "envoyproxy []", "unlock"}, f.take())
}
