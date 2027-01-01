package services

import (
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/google/uuid"
)

// ValidateStreamPortsForTest and CheckUsedClaimsKeptForTest expose the claim
// validators to the external test package; Create/Update call them.
func ValidateStreamPortsForTest(s *StreamService, tmpl *models.DomainTemplate, selfID *uuid.UUID, ports models.StreamPorts) (models.StreamPorts, error) {
	return s.validateStreamPorts(tmpl, selfID, ports)
}

func CheckUsedClaimsKeptForTest(s *StreamService, stream *models.Stream, next models.StreamPorts) error {
	return s.checkUsedClaimsKept(stream, next)
}

// EmailExplicitlyUnverifiedForTest exposes the email_verified reading to the
// external test package; HandleCallback calls it.
func EmailExplicitlyUnverifiedForTest(claim any) bool {
	return emailExplicitlyUnverified(claim)
}

// CheckSignInPolicyForTest, ForceSSOActiveForTest and
// MustEndForcedSessionsForTest expose the sign-in policy to the external test
// package.
func CheckSignInPolicyForTest(cfg *models.SSOConfig, email string) error {
	return checkSignInPolicy(cfg, email)
}

func ForceSSOActiveForTest(cfg *models.SSOConfig) bool { return forceSSOActive(cfg) }

func MustEndForcedSessionsForTest(before, after *models.SSOConfig) bool {
	return mustEndForcedSessions(before, after)
}
