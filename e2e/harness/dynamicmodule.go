//go:build e2e

package harness

import (
	"os"
	"strings"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/models"
)

// DynamicModuleHeader is the response header that the Envoy dynamic modules of
// e2e/servers/module-host set to their version, "v1" or "v2".
const DynamicModuleHeader = "x-fg-module"

// DynamicModule returns one version of the module, served inside the cluster.
// The backend runs outside it in CI, so it can't check the file and only warns.
// The checksum comes from the image, as for WasmFilterSHA256.
func DynamicModule(t *testing.T, version string) *models.DynamicModuleExtensionConfig {
	t.Helper()
	env := "E2E_DYNAMIC_MODULE_" + strings.ToUpper(version) + "_SHA256"
	sha := os.Getenv(env)
	if sha == "" {
		t.Fatalf("%s is unset. To run this test outside CI, set it to the output of:\n"+
			"  docker run --rm --entrypoint cat fastgateway-module-host:latest /usr/share/nginx/html/%s.so.sha256", env, version)
	}
	return &models.DynamicModuleExtensionConfig{
		URL:    "http://module-host-service.default.svc.cluster.local/" + version + ".so",
		SHA256: sha,
	}
}

// SkipIfNoDynamicModules skips the test when the Envoy Gateway version is below
// 1.8, or unknown.
func SkipIfNoDynamicModules(t *testing.T, egVersion string) {
	t.Helper()
	maj, min, ok := parseMajorMinor(egVersion)
	if !ok || maj < 1 || (maj == 1 && min < 8) {
		t.Skipf("dynamic modules require Envoy Gateway >= 1.8; got %q", egVersion)
	}
}
