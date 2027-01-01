package capabilities

import "testing"

func TestEvaluate(t *testing.T) {
	cases := []struct {
		name     string
		versions Versions
		want     map[string]bool
	}{
		{"eg110 gw16 -> both v1/streams", Versions{"1.10.1", "1.6.1"}, map[string]bool{"streams": true, "l4RouteV1": true}},
		{"eg19 gw16 -> both v1/streams", Versions{"1.9.1", "1.6.1"}, map[string]bool{"streams": true, "l4RouteV1": true}},
		{"eg18 gw15 -> streams yes, l4 alpha", Versions{"1.8.4", "1.5.1"}, map[string]bool{"streams": true, "l4RouteV1": false}},
		{"eg17 gw14 -> neither", Versions{"1.7.5", "1.4.1"}, map[string]bool{"streams": false, "l4RouteV1": false}},
		{"leading v tolerated", Versions{"v1.9.1", "v1.6.1"}, map[string]bool{"streams": true, "l4RouteV1": true}},
		{"future major -> true", Versions{"2.0.0", "2.0.0"}, map[string]bool{"streams": true, "l4RouteV1": true}},
		{"empty -> defaults (both true)", Versions{"", ""}, map[string]bool{"streams": true, "l4RouteV1": true}},
		{"garbage -> defaults (both true)", Versions{"latest", "dev"}, map[string]bool{"streams": true, "l4RouteV1": true}},
		{"bare major -> defaults", Versions{"1", "1"}, map[string]bool{"streams": true, "l4RouteV1": true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Evaluate(c.versions)
			for k, want := range c.want {
				if got[k] != want {
					t.Errorf("%s: cap %q = %v, want %v", c.name, k, got[k], want)
				}
			}
		})
	}
}

func TestLookup(t *testing.T) {
	if c, ok := Lookup("streams"); !ok || !c.Exposed {
		t.Fatalf("streams must exist and be Exposed; got %+v ok=%v", c, ok)
	}
	if c, ok := Lookup("l4RouteV1"); !ok || c.Exposed {
		t.Fatalf("l4RouteV1 must exist and be internal (not Exposed); got %+v ok=%v", c, ok)
	}
	if _, ok := Lookup("nope"); ok {
		t.Fatal("unknown capability must return ok=false")
	}
}

func TestEvaluate_EG110Capabilities(t *testing.T) {
	exposed := map[string]bool{
		CapHealthCheckOptions:    true,
		CapRetryAfterToggle:      true,
		CapCORSOriginRegex:       true,
		CapUDPClientIPRules:      true,
		CapWasmVMSharing:         true,
		CapEG110StrictValidation: false,
	}
	cases := []struct {
		envoyGateway string
		want         bool
	}{
		{"1.9.5", false},
		{"1.10.0", true},
		{"v1.10.1", true},
		{"2.0.0", true},
		{"", false},
	}
	for _, c := range cases {
		t.Run("eg="+c.envoyGateway, func(t *testing.T) {
			// GatewayAPI is deliberately new: these must read EnvoyGateway only.
			got := Evaluate(Versions{EnvoyGateway: c.envoyGateway, GatewayAPI: "2.0.0"})
			for name := range exposed {
				v, ok := got[name]
				if !ok {
					t.Errorf("cap %q is not registered", name)
				}
				if v != c.want {
					t.Errorf("cap %q = %v, want %v", name, v, c.want)
				}
			}
		})
	}
	for name, want := range exposed {
		if c, ok := Lookup(name); !ok || c.Exposed != want {
			t.Errorf("cap %q: Exposed = %v (found %v), want %v", name, c.Exposed, ok, want)
		}
	}
}

func TestEvaluate_HTTP3WithClientValidation(t *testing.T) {
	cases := []struct {
		envoyGateway string
		want         bool
	}{
		{"1.7.5", false},
		{"1.8.4", true},
		{"1.10.1", true},
		{"", true},
		{"unknown", true},
	}
	for _, c := range cases {
		t.Run("eg="+c.envoyGateway, func(t *testing.T) {
			got := Evaluate(Versions{EnvoyGateway: c.envoyGateway})
			v, ok := got[CapHTTP3WithClientValidation]
			if !ok || v != c.want {
				t.Errorf("cap %q = %v (registered %v), want %v", CapHTTP3WithClientValidation, v, ok, c.want)
			}
		})
	}
	if c, ok := Lookup(CapHTTP3WithClientValidation); !ok || c.Exposed {
		t.Errorf("%q must exist and not be Exposed; got %+v ok=%v", CapHTTP3WithClientValidation, c, ok)
	}
}

func TestEvaluate_MLDSACertificates(t *testing.T) {
	cases := []struct {
		envoyGateway string
		want         bool
	}{
		{"1.9.1", false},
		{"1.10.1", true},
		{"", false},
		{"unknown", false},
	}
	for _, c := range cases {
		t.Run("eg="+c.envoyGateway, func(t *testing.T) {
			got := Evaluate(Versions{EnvoyGateway: c.envoyGateway, GatewayAPI: "2.0.0"})
			v, ok := got[CapMLDSACertificates]
			if !ok || v != c.want {
				t.Errorf("cap %q = %v (registered %v), want %v", CapMLDSACertificates, v, ok, c.want)
			}
		})
	}
	c, ok := Lookup(CapMLDSACertificates)
	if !ok || !c.Exposed || c.DefaultWhenUnknown || c.MinMajor != 1 || c.MinMinor != 10 {
		t.Errorf("%q must be exposed, EG >= 1.10, off when unknown; got %+v ok=%v", CapMLDSACertificates, c, ok)
	}
}
