package services

import (
	"reflect"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/stretchr/testify/assert"
)

// Rolling back a route sends its saved extensions through the normal update.
// An extension left out here is removed from the route.
func TestMapExtensionPolicyToInput_KeepsEverything(t *testing.T) {
	var cfg models.EnvoyExtensionPolicyConfig
	v := reflect.ValueOf(&cfg).Elem()
	for i := range v.NumField() {
		v.Field(i).Set(reflect.New(v.Field(i).Type().Elem()))
	}

	got := reflect.ValueOf(mapEnvoyExtensionPolicyConfigToInput(&cfg)).Elem()
	for i := range v.NumField() {
		name := v.Type().Field(i).Name
		assert.Equal(t, v.Field(i).Interface(), got.FieldByName(name).Interface(), name)
		assert.False(t, got.FieldByName(name).IsNil(), name)
	}
}
