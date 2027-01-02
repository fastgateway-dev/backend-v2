package services

import (
	"context"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/google/uuid"
)

// NoModules is a TemplateModules for tests of templates without any.
type NoModules struct{}

func (NoModules) WithTemplateLock(_ context.Context, _ uuid.UUID, fn func() error) error { return fn() }

func (NoModules) Registered(uuid.UUID) ([]models.RegisteredModule, error) { return nil, nil }
