package services

import (
	"crypto/x509"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/fastgateway-dev/backend-v2/internal/accesslog"
	"github.com/fastgateway-dev/backend-v2/internal/models"
)

// ErrInvalidLogsSettings is returned for log settings that can't work.
var ErrInvalidLogsSettings = errors.New("invalid logs settings")

// LogsSettingsInput is the part of a project update about its log system. A
// field that is left out keeps its value.
type LogsSettingsInput struct {
	LogsType          *string `json:"logsType,omitempty"` // "loki" | "victorialogs"
	LogsEndpointURL   *string `json:"logsEndpointUrl,omitempty"`
	LogsAuthType      *string `json:"logsAuthType,omitempty"` // "none" | "bearer" | "basic"
	LogsUsername      *string `json:"logsUsername,omitempty"`
	LogsPassword      *string `json:"logsPassword,omitempty"` // plaintext in, encrypted at rest
	LogsToken         *string `json:"logsToken,omitempty"`    // plaintext in, encrypted at rest
	LogsTLSSkipVerify *bool   `json:"logsTlsSkipVerify,omitempty"`
	LogsCACert        *string `json:"logsCaCert,omitempty"`
	LogsTenant        *string `json:"logsTenant,omitempty"`
	// LogsLabelFilters replaces the whole filter; {} clears it.
	LogsLabelFilters *models.Labels `json:"logsLabelFilters,omitempty"`
}

var (
	// VictoriaLogs field names are freer than Loki labels: collectors write
	// names such as kubernetes.pod_labels.app or k8s-cluster.
	victoriaLogsFieldRegex  = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_./-]*$`)
	victoriaLogsTenantRegex = regexp.MustCompile(`^[0-9]{1,10}(:[0-9]{1,10})?$`)
	lokiTenantRegex         = regexp.MustCompile(`^[A-Za-z0-9!._*'()|-]{1,150}$`)
)

func (s *ProjectService) applyLogsSettings(p *models.Project, in *LogsSettingsInput) error {
	if *in == (LogsSettingsInput{}) {
		return nil
	}
	invalid := func(format string, args ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrInvalidLogsSettings}, args...)...)
	}

	authType := p.LogsAuthType
	if in.LogsAuthType != nil {
		authType = *in.LogsAuthType
	}
	if in.LogsEndpointURL != nil && *in.LogsEndpointURL != p.LogsEndpointURL {
		if *in.LogsEndpointURL != "" {
			if err := validateEndpointURL("logsEndpointUrl", *in.LogsEndpointURL); err != nil {
				return err
			}
			missing := func(v *string) bool { return v == nil || *v == "" }
			if authType == "bearer" && missing(in.LogsToken) {
				return fmt.Errorf("%w: changing logsEndpointUrl requires logsToken in the same request", ErrCredentialRebindRequired)
			}
			if authType == "basic" && missing(in.LogsPassword) {
				return fmt.Errorf("%w: changing logsEndpointUrl requires logsPassword in the same request", ErrCredentialRebindRequired)
			}
		}
		// The stored secrets belonged to the old endpoint.
		p.LogsTokenEncrypted, p.LogsPasswordEncrypted = "", ""
		p.LogsEndpointURL = *in.LogsEndpointURL
	}

	for _, f := range []struct {
		in  *string
		out *string
	}{
		{in.LogsType, &p.LogsType}, {in.LogsAuthType, &p.LogsAuthType}, {in.LogsUsername, &p.LogsUsername},
		{in.LogsCACert, &p.LogsCACert}, {in.LogsTenant, &p.LogsTenant},
	} {
		if f.in != nil {
			*f.out = *f.in
		}
	}
	if in.LogsTLSSkipVerify != nil {
		p.LogsTLSSkipVerify = *in.LogsTLSSkipVerify
	}
	if in.LogsLabelFilters != nil {
		p.LogsLabelFilters = *in.LogsLabelFilters
	}
	for _, f := range []struct {
		in  *string
		out *string
	}{{in.LogsToken, &p.LogsTokenEncrypted}, {in.LogsPassword, &p.LogsPasswordEncrypted}} {
		switch {
		case f.in == nil:
		case *f.in == "":
			*f.out = ""
		default:
			enc, err := s.encryptToken(*f.in)
			if err != nil {
				return fmt.Errorf("encrypt logs credential: %w", err)
			}
			*f.out = enc
		}
	}

	switch p.LogsAuthType {
	case "none", "bearer", "basic":
	default:
		return invalid("logsAuthType must be none, bearer or basic")
	}
	if p.LogsType != "" && p.LogsType != accesslog.TypeLoki && p.LogsType != accesslog.TypeVictoriaLogs {
		return invalid("logsType must be loki or victorialogs")
	}
	if p.LogsEndpointURL == "" {
		return nil // off; the rest is checked when it is turned on
	}
	if p.LogsType == "" {
		return invalid("logsType is required with logsEndpointUrl")
	}
	if p.LogsCACert != "" && !x509.NewCertPool().AppendCertsFromPEM([]byte(p.LogsCACert)) {
		return invalid("logsCaCert is not a PEM certificate")
	}
	loki := p.LogsType == accesslog.TypeLoki
	switch {
	case p.LogsTenant == "":
	case loki && !lokiTenantRegex.MatchString(p.LogsTenant):
		return invalid("logsTenant has characters that Loki doesn't allow")
	case !loki && !victoriaLogsTenantRegex.MatchString(p.LogsTenant):
		return invalid("logsTenant must be an AccountID such as 12, or AccountID:ProjectID such as 12:3")
	}
	if len(p.LogsLabelFilters) > models.MaxLabels {
		return invalid("at most %d labels are allowed", models.MaxLabels)
	}
	if loki && len(p.LogsLabelFilters) == 0 {
		return invalid("Loki needs at least one label in logsLabelFilters")
	}
	for name, value := range p.LogsLabelFilters {
		if loki && (!promLabelNameRegex.MatchString(name) || strings.HasPrefix(name, "__")) {
			return invalid("label name %q must use letters, digits and underscores, and not start with a digit or two underscores", name)
		}
		if !loki && (!victoriaLogsFieldRegex.MatchString(name) || len(name) > 128 || name == "_time" || name == "_msg") {
			return invalid("field name %q can't be used in the filter", name)
		}
		if value == "" || len(value) > maxMetricsLabelFilterValue || !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
			return invalid("the value of %q must be 1 to %d characters", name, maxMetricsLabelFilterValue)
		}
	}
	return nil
}
