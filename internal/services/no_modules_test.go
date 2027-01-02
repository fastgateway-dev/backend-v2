package services

import (
	"context"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/modulecheck"
	"github.com/google/uuid"
)

// NoModules is a TemplateModules and a ModuleManager for tests without any.
type NoModules struct{}

func (NoModules) WithTemplateLock(_ context.Context, _ uuid.UUID, fn func() error) error { return fn() }

func (NoModules) Registered(uuid.UUID) ([]models.RegisteredModule, error) { return nil, nil }

func (NoModules) Validate(context.Context, uuid.UUID, *uuid.UUID, *models.DynamicModuleExtensionConfig, *models.DynamicModuleExtensionConfig) (*modulecheck.Result, error) {
	return nil, nil
}

func (NoModules) Deploy(_ context.Context, _ *uuid.UUID, _ models.ModuleOwner, _ *models.DynamicModuleExtensionConfig, apply func(stopped bool) error) error {
	return apply(false)
}

func (NoModules) Stopped(*uuid.UUID, *models.DynamicModuleExtensionConfig) bool { return false }

func (NoModules) RoutesWithOwnExtensions(uuid.UUID) ([]models.RouteRef, error) { return nil, nil }
