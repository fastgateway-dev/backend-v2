package services_test

import (
	"context"

	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/capabilities"
	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/mocks"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/modulecheck"
	"github.com/fastgateway-dev/backend-v2/internal/services"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// memoryModules is the repository in memory. It records the order of changes.
type memoryModules struct {
	failDelete error
	uses       []models.DynamicModuleUse
	stopped    []models.StoppedDynamicModule
	locks      int

	ownExtensions []models.RouteRef
	places        map[uuid.UUID]modulePlace // by owner
	log           *[]string
}

type modulePlace struct {
	name, namespace string
	domain          uuid.UUID
}

// modulePolicies records which namespaces' live policies were changed.
type modulePolicies struct {
	log  *[]string
	fail map[string]error // by namespace
}

func (p *modulePolicies) SetDynamicModuleStopped(_ context.Context, _ uuid.UUID, namespace, _, _ string, stopped bool) ([]string, error) {
	*p.log = append(*p.log, fmt.Sprintf("policies %s stopped=%v", namespace, stopped))
	if err := p.fail[namespace]; err != nil {
		return []string{namespace + "/policy"}, err
	}
	return nil, nil
}

func (m *memoryModules) note(format string, a ...any) {
	*m.log = append(*m.log, fmt.Sprintf(format, a...))
}

func (m *memoryModules) WithTemplateLock(_ context.Context, _ uuid.UUID, fn func() error) error {
	m.locks++
	m.note("lock")
	defer m.note("unlock")
	return fn()
}

func sameOwner(u models.DynamicModuleUse, o models.ModuleOwner) bool {
	same := func(a, b *uuid.UUID) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	return same(u.RouteID, o.RouteID) && same(u.DomainID, o.DomainID)
}

func (m *memoryModules) AddUse(use *models.DynamicModuleUse) error {
	m.note("add %s", use.SHA256[:1])
	for i, u := range m.uses {
		if u.Name == use.Name && sameOwner(u, models.ModuleOwner{RouteID: use.RouteID, DomainID: use.DomainID}) {
			m.uses[i].Registered = u.Registered || use.Registered
			return nil
		}
	}
	m.uses = append(m.uses, *use)
	return nil
}

func (m *memoryModules) DeleteUses(_ uuid.UUID, owner models.ModuleOwner, except string) (int64, error) {
	if m.failDelete != nil {
		return 0, m.failDelete
	}
	n := len(m.uses)
	m.uses = slices.DeleteFunc(m.uses, func(u models.DynamicModuleUse) bool { return sameOwner(u, owner) && u.Name != except })
	if d := n - len(m.uses); d > 0 {
		m.note("release")
		return int64(d), nil
	}
	return 0, nil
}

func (m *memoryModules) Unregister(_ uuid.UUID, owner models.ModuleOwner, name string) (int64, error) {
	for i, u := range m.uses {
		if sameOwner(u, owner) && u.Name == name && u.Registered {
			m.note("unregister %s", u.SHA256[:1])
			m.uses[i].Registered = false
			return 1, nil
		}
	}
	return 0, nil
}

func (m *memoryModules) HasUses(_ uuid.UUID, owner models.ModuleOwner) (bool, error) {
	return slices.ContainsFunc(m.uses, func(u models.DynamicModuleUse) bool { return sameOwner(u, owner) }), nil
}

func (m *memoryModules) ListUsers(uuid.UUID) ([]models.DynamicModuleUser, error) {
	var out []models.DynamicModuleUser
	for _, u := range m.uses {
		p := m.places[ownerID(models.ModuleOwner{RouteID: u.RouteID, DomainID: u.DomainID})]
		user := models.DynamicModuleUser{Name: u.Name, URL: u.URL, SHA256: u.SHA256, RouteID: u.RouteID, OwnerName: p.name, Namespace: p.namespace}
		if p.namespace != "" {
			user.DomainID = &p.domain
		}
		out = append(out, user)
	}
	slices.SortFunc(out, func(a, b models.DynamicModuleUser) int {
		return strings.Compare(a.SHA256+a.OwnerName, b.SHA256+b.OwnerName)
	})
	return out, nil
}

func (m *memoryModules) ListRegistered(uuid.UUID) ([]models.RegisteredModule, error) {
	var out []models.RegisteredModule
	for _, u := range m.uses {
		r := models.RegisteredModule{Name: u.Name, URL: u.URL, SHA256: u.SHA256}
		if u.Registered && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memoryModules) SetRegistered(_ uuid.UUID, sha string, registered bool) error {
	m.note("registered=%v %s", registered, sha[:1])
	for i := range m.uses {
		if m.uses[i].SHA256 == sha {
			m.uses[i].Registered = registered
		}
	}
	return nil
}

func (m *memoryModules) IsStopped(_ uuid.UUID, sha string) (bool, error) {
	return slices.ContainsFunc(m.stopped, func(s models.StoppedDynamicModule) bool { return s.SHA256 == sha }), nil
}

func (m *memoryModules) Stop(s *models.StoppedDynamicModule) error {
	m.note("stop %s", s.SHA256[:1])
	if ok, _ := m.IsStopped(s.DomainTemplateID, s.SHA256); !ok {
		m.stopped = append(m.stopped, *s)
	}
	return nil
}

func (m *memoryModules) Allow(_ uuid.UUID, sha string) error {
	m.note("allow %s", sha[:1])
	m.stopped = slices.DeleteFunc(m.stopped, func(s models.StoppedDynamicModule) bool { return s.SHA256 == sha })
	return nil
}

func (m *memoryModules) ListRoutesWithOwnExtensions(uuid.UUID) ([]models.RouteRef, error) {
	return m.ownExtensions, nil
}

func (m *memoryModules) ListStopped(uuid.UUID) ([]models.StoppedDynamicModule, error) {
	return m.stopped, nil
}

// moduleCluster is a services.GatewayClassApplier that records which files each
// EnvoyProxy write lists.
type moduleCluster struct {
	services.GatewayClassApplier
	log  *[]string
	fail map[int]error // by write, from 1
	n    int
	last *kubernetes.EnvoyProxyConfig
}

func (c *moduleCluster) UpdateEnvoyProxy(_ context.Context, _ uuid.UUID, cfg *kubernetes.EnvoyProxyConfig) error {
	c.n++
	c.last = cfg
	var files []string
	for _, m := range cfg.DynamicModules {
		files = append(files, m.SHA256[:1])
	}
	slices.Sort(files)
	*c.log = append(*c.log, "envoyproxy ["+strings.Join(files, " ")+"]")
	return c.fail[c.n]
}

// moduleCaps is a cluster that supports dynamic modules, or not.
type moduleCaps bool

func (c moduleCaps) Has(_ context.Context, _ uuid.UUID, name string) bool {
	return bool(c) && name == capabilities.CapDynamicModules
}

// moduleChecker answers every check and counts them.
type moduleChecker struct {
	result modulecheck.Result
	err    error
	calls  int
}

func (c *moduleChecker) Check(context.Context, string, string) (modulecheck.Result, error) {
	c.calls++
	return c.result, c.err
}

type modulesFixture struct {
	*services.DynamicModules
	checker  *moduleChecker
	repo     *memoryModules
	cluster  *moduleCluster
	policies *modulePolicies
	template *models.DomainTemplate
	log      []string
}

func newModulesFixture(t *testing.T) *modulesFixture { return newModulesFixtureOn(t, true) }

func newModulesFixtureOn(t *testing.T, supported moduleCaps) *modulesFixture {
	f := &modulesFixture{template: &models.DomainTemplate{ID: uuid.New(), ProjectID: uuid.New(), K8sEnvoyProxyName: "tpl-config"}}
	f.repo = &memoryModules{log: &f.log, places: map[uuid.UUID]modulePlace{}}
	f.policies = &modulePolicies{log: &f.log, fail: map[string]error{}}
	f.cluster = &moduleCluster{log: &f.log, fail: map[int]error{}}
	f.checker = &moduleChecker{result: modulecheck.Result{SizeBytes: 9, Arch: "arm64"}}
	templates := mocks.NewMockDomainTemplateRepository(t)
	templates.On("GetByID", f.template.ID).Return(f.template, nil).Maybe()
	f.DynamicModules = services.NewDynamicModules(services.DynamicModulesDeps{Repo: f.repo, TemplateRepo: templates, K8sGateways: f.cluster, K8sPolicies: f.policies, Capabilities: supported, Checker: f.checker})
	return f
}

// file returns a module whose checksum is c, repeated.
func file(c string) *models.DynamicModuleExtensionConfig {
	return &models.DynamicModuleExtensionConfig{URL: "https://example.com/" + c + ".so", SHA256: strings.Repeat(c, 64)}
}

func (f *modulesFixture) deploy(owner models.ModuleOwner, m *models.DynamicModuleExtensionConfig, applyErr error) error {
	return f.Deploy(context.Background(), &f.template.ID, owner, m, func(stopped bool) error {
		f.log = append(f.log, fmt.Sprintf("apply stopped=%v", stopped))
		return applyErr
	})
}

// take returns the log so far and starts a new one.
func (f *modulesFixture) take() []string { l := f.log; f.log = nil; return l }

func owner() models.ModuleOwner { id := uuid.New(); return models.ModuleOwner{RouteID: &id} }

func TestDynamicModules_DeployOrder(t *testing.T) {
	f := newModulesFixture(t)
	route, other := owner(), owner()

	require.NoError(t, f.deploy(route, file("a"), nil))
	assert.Equal(t, []string{"lock", "envoyproxy [a]", "add a", "apply stopped=false", "unlock"}, f.take(), "a policy must never name a file the gateway doesn't list")
	assert.Equal(t, "tpl-config", f.cluster.last.Name, "the whole template is written, not only its modules")

	require.NoError(t, f.deploy(route, file("b"), nil))
	assert.Equal(t, []string{"lock", "envoyproxy [a b]", "add b", "apply stopped=false", "release", "envoyproxy [b]", "unlock"}, f.take())

	require.NoError(t, f.deploy(other, file("b"), nil))
	f.take()
	require.NoError(t, f.deploy(route, nil, nil))
	assert.Equal(t, []string{"lock", "apply stopped=false", "release", "envoyproxy [b]", "unlock"}, f.take(), "the other route still uses b")
	require.NoError(t, f.deploy(other, nil, nil))
	assert.Equal(t, []string{"lock", "apply stopped=false", "release", "envoyproxy []", "unlock"}, f.take())
}

func TestDynamicModules_NoModuleCostsNothing(t *testing.T) {
	f := newModulesFixture(t)
	require.NoError(t, f.deploy(owner(), nil, nil))
	assert.Equal(t, []string{"apply stopped=false"}, f.take())
	require.ErrorIs(t, f.deploy(owner(), nil, assert.AnError), assert.AnError)
}

func TestDynamicModules_Failures(t *testing.T) {
	t.Run("registration", func(t *testing.T) {
		f := newModulesFixture(t)
		f.cluster.fail[1] = assert.AnError
		require.ErrorIs(t, f.deploy(owner(), file("a"), nil), assert.AnError)
		assert.Equal(t, []string{"lock", "envoyproxy [a]", "unlock"}, f.take())
		assert.Empty(t, f.repo.uses, "a file the cluster refused must not be in later template saves")
	})
	t.Run("apply", func(t *testing.T) {
		f := newModulesFixture(t)
		route := owner()
		require.NoError(t, f.deploy(route, file("a"), nil))
		f.take()
		require.ErrorIs(t, f.deploy(route, file("b"), assert.AnError), assert.AnError)
		assert.NotContains(t, f.take(), "release", "a live policy may still use the old file")
		assert.Len(t, f.repo.uses, 2)
		require.ErrorIs(t, f.deploy(route, nil, assert.AnError), assert.AnError)
		assert.NotContains(t, f.take(), "release")
	})
	t.Run("clean-up", func(t *testing.T) {
		f := newModulesFixture(t)
		route := owner()
		require.NoError(t, f.deploy(route, file("a"), nil))
		f.cluster.fail[2] = assert.AnError
		require.NoError(t, f.deploy(route, nil, nil), "the route is fine; only an unused entry is left")
		assert.Empty(t, f.repo.uses)
	})
	t.Run("clean-up in the database", func(t *testing.T) {
		f := newModulesFixture(t)
		route := owner()
		require.NoError(t, f.deploy(route, file("a"), nil))
		f.repo.failDelete = assert.AnError
		require.NoError(t, f.deploy(route, nil, nil), "the route is live; the next deploy cleans up")
		f.repo.failDelete = nil
		f.take()
		require.NoError(t, f.deploy(route, nil, nil))
		assert.Contains(t, f.take(), "envoyproxy []")
	})
}

func TestDynamicModules_DeployStoppedFile(t *testing.T) {
	f := newModulesFixture(t)
	route := owner()
	f.repo.stopped = []models.StoppedDynamicModule{{SHA256: file("a").SHA256}}
	require.NoError(t, f.deploy(route, file("a"), nil))
	assert.Equal(t, []string{"lock", "add a", "apply stopped=true", "unlock"}, f.take())
	require.Len(t, f.repo.uses, 1, "so that allowing it can register it again")
	assert.False(t, f.repo.uses[0].Registered)
}

func TestDynamicModules_Limit(t *testing.T) {
	f := newModulesFixture(t)
	for i := range 16 {
		require.NoError(t, f.deploy(owner(), file(fmt.Sprintf("%x", i)), nil))
	}
	f.take()
	require.NoError(t, f.deploy(owner(), file("3"), nil), "a file that is already there")
	f.take()

	seventeenth := file("a")
	seventeenth.URL += "?v=2"
	require.ErrorIs(t, f.deploy(owner(), seventeenth, nil), services.ErrTooManyModules)
	assert.Equal(t, []string{"lock", "unlock"}, f.take())
}

// A template is saved from its own row, which doesn't list the modules.
func TestDomainTemplate_KeepsDynamicModules(t *testing.T) {
	f := newModulesFixture(t)
	require.NoError(t, f.deploy(owner(), file("a"), nil))
	f.take()
	templates := mocks.NewMockDomainTemplateRepository(t)
	templates.On("GetByID", f.template.ID).Return(f.template, nil)
	templates.On("Update", mock.Anything).Run(func(mock.Arguments) { f.log = append(f.log, "save") }).Return(nil)
	svc := services.NewDomainTemplateService(templates, mocks.NewMockProjectRepository(t), mocks.NewMockDomainRepository(t), f.cluster, nil, f.DynamicModules)

	_, err := svc.Update(f.template.ID, &services.UpdateDomainTemplateInput{Annotations: map[string]string{"a": "b"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"lock", "envoyproxy [a]", "save", "unlock"}, f.take(), "the lock covers reading the template too")

	name := file("a").RegisteredName()
	manifests, err := svc.GetManifests(f.template.ID)
	require.NoError(t, err)
	assert.Contains(t, manifests.EnvoyProxyYaml, name)
	preview, err := svc.PreviewChanges(f.template.ID, &services.UpdateDomainTemplateInput{}, uuid.Nil, &services.PreviewChangesOptions{})
	require.NoError(t, err)
	assert.Contains(t, preview.CurrentEnvoyProxyYaml, name)
	assert.Equal(t, preview.CurrentEnvoyProxyYaml, preview.ProposedEnvoyProxyYaml)
}

func TestDynamicModules_KeepsFileThatIsStillUsed(t *testing.T) {
	f := newModulesFixture(t)
	route := owner()
	require.NoError(t, f.deploy(route, file("a"), nil))
	require.NoError(t, f.deploy(route, file("b"), fmt.Errorf("%w: a client policy is left", services.ErrModuleStillUsed)), "the deploy itself worked")
	assert.Len(t, f.repo.uses, 2)
}

func TestDynamicModules_NeedsAGatewayTemplate(t *testing.T) {
	f := newModulesFixture(t)
	applied := false
	apply := func(bool) error { applied = true; return nil }
	require.NoError(t, f.Deploy(context.Background(), nil, owner(), nil, apply))
	assert.True(t, applied)
	require.ErrorIs(t, f.Deploy(context.Background(), nil, owner(), file("a"), apply), services.ErrModuleNeedsTemplate)
	_, err := f.Validate(context.Background(), uuid.New(), nil, file("a"), nil)
	require.ErrorIs(t, err, services.ErrModuleNeedsTemplate)
}

func TestDynamicModules_Validate(t *testing.T) {
	validate := func(f *modulesFixture, module, previous *models.DynamicModuleExtensionConfig) (*modulecheck.Result, error) {
		return f.Validate(context.Background(), f.template.ProjectID, &f.template.ID, module, previous)
	}
	t.Run("fine", func(t *testing.T) {
		f := newModulesFixture(t)
		upper := file("a")
		upper.SHA256 = strings.ToUpper(upper.SHA256)
		got, err := validate(f, upper, nil)
		require.NoError(t, err)
		assert.Equal(t, &modulecheck.Result{SizeBytes: 9, Arch: "arm64"}, got)
		assert.Equal(t, file("a").SHA256, upper.SHA256, "stored in the form Envoy Gateway accepts")
		assert.Empty(t, f.log, "saving changes nothing on the gateway")
	})
	t.Run("no module", func(t *testing.T) {
		f := newModulesFixtureOn(t, false)
		got, err := validate(f, nil, file("a"))
		require.NoError(t, err, "removing one works on any version")
		assert.Nil(t, got)
	})
	t.Run("old or unknown version", func(t *testing.T) {
		f := newModulesFixtureOn(t, false)
		_, err := validate(f, file("a"), nil)
		require.ErrorIs(t, err, services.ErrInvalidDynamicModule)
		assert.ErrorContains(t, err, "requires Envoy Gateway 1.8 or later")
		_, err = validate(f, file("a"), file("a"))
		require.NoError(t, err, "an unchanged one stays editable")
		changed := file("a")
		changed.FilterName = "other"
		_, err = validate(f, changed, file("a"))
		require.Error(t, err)
		assert.Zero(t, f.checker.calls)
	})
	t.Run("bad field", func(t *testing.T) {
		f := newModulesFixture(t)
		_, err := validate(f, &models.DynamicModuleExtensionConfig{URL: "ftp://x", SHA256: "a"}, nil)
		require.ErrorIs(t, err, services.ErrInvalidDynamicModule)
		assert.Zero(t, f.checker.calls)
	})
	t.Run("unchanged file", func(t *testing.T) {
		f := newModulesFixture(t)
		changed := file("a")
		changed.FilterName = "other"
		got, err := validate(f, changed, file("a"))
		require.NoError(t, err)
		assert.Nil(t, got)
		assert.Zero(t, f.checker.calls)
		moved := file("a")
		moved.URL += "?v=2"
		_, err = validate(f, moved, file("a"))
		require.NoError(t, err)
		assert.Equal(t, 1, f.checker.calls)
	})
	t.Run("rejected file", func(t *testing.T) {
		f := newModulesFixture(t)
		f.checker.err = fmt.Errorf("%w: it is a text file", modulecheck.ErrRejected)
		_, err := validate(f, file("a"), nil)
		require.ErrorIs(t, err, services.ErrInvalidDynamicModule)
		assert.ErrorContains(t, err, "it is a text file")
	})
	t.Run("unreachable file", func(t *testing.T) {
		f := newModulesFixture(t)
		f.checker.result = modulecheck.Result{Warning: "couldn't reach it"}
		got, err := validate(f, file("a"), nil)
		require.NoError(t, err)
		assert.Equal(t, "couldn't reach it", got.Warning)
	})
	t.Run("stopped file", func(t *testing.T) {
		f := newModulesFixture(t)
		f.repo.stopped = []models.StoppedDynamicModule{{SHA256: file("a").SHA256}}
		_, err := validate(f, file("a"), file("a"))
		require.ErrorIs(t, err, services.ErrModuleStopped)
		require.ErrorIs(t, err, services.ErrInvalidDynamicModule)
		assert.True(t, f.Stopped(&f.template.ID, file("a")))
		assert.False(t, f.Stopped(&f.template.ID, file("b")))
		assert.False(t, f.Stopped(nil, file("a")))
		assert.False(t, f.Stopped(&f.template.ID, nil))
	})
	t.Run("17th file", func(t *testing.T) {
		f := newModulesFixture(t)
		for i := range 16 {
			require.NoError(t, f.deploy(owner(), file(fmt.Sprintf("%x", i)), nil))
		}
		seventeenth := file("a")
		seventeenth.URL += "?v=2"
		_, err := validate(f, seventeenth, nil)
		require.ErrorIs(t, err, services.ErrTooManyModules)
		require.ErrorIs(t, err, services.ErrInvalidDynamicModule)
		assert.Zero(t, f.checker.calls)
	})
}

func TestNewDynamicModules_RequiresItsDependencies(t *testing.T) {
	assert.PanicsWithValue(t, "services.NewDynamicModules: missing required dependency: Repo, TemplateRepo, K8sGateways, K8sPolicies, Capabilities, Checker", func() { services.NewDynamicModules(services.DynamicModulesDeps{}) })
}
