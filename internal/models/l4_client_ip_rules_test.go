package models_test

import (
	"fmt"
	"testing"

	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestL4ClientIPRules_Normalize(t *testing.T) {
	entries := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("10.0.%d.%d", i/256, i%256)
		}
		return out
	}

	t.Run("canonical forms", func(t *testing.T) {
		r := &models.L4ClientIPRules{
			Allow: []string{"10.0.0.1", "2001:DB8::1", "10.0.0.0/8"},
			Deny:  []string{"192.168.1.7/24", "2001:DB8:1::/48"},
		}
		require.NoError(t, r.Normalize())
		assert.Equal(t, []string{"10.0.0.1/32", "2001:db8::1/128", "10.0.0.0/8"}, r.Allow)
		assert.Equal(t, []string{"192.168.1.0/24", "2001:db8:1::/48"}, r.Deny)
	})

	t.Run("100 entries per list are accepted", func(t *testing.T) {
		require.NoError(t, (&models.L4ClientIPRules{Allow: entries(100)}).Normalize())
	})

	rejected := map[string]struct {
		rules models.L4ClientIPRules
		want  string
	}{
		"bad address":        {models.L4ClientIPRules{Allow: []string{"10.0.0.300"}}, "allow[0]"},
		"bad prefix":         {models.L4ClientIPRules{Deny: []string{"10.0.0.0/33"}}, "deny[0]"},
		"empty entry":        {models.L4ClientIPRules{Allow: []string{""}}, "allow[0]"},
		"zoned address":      {models.L4ClientIPRules{Allow: []string{"fe80::1%eth0"}}, "allow[0]"},
		"101 allow entries":  {models.L4ClientIPRules{Allow: entries(101)}, "at most 100"},
		"101 deny entries":   {models.L4ClientIPRules{Deny: entries(101)}, "at most 100"},
		"duplicate in allow": {models.L4ClientIPRules{Allow: []string{"10.0.0.1", "10.0.0.1/32"}}, "duplicate"},
		"duplicate in deny":  {models.L4ClientIPRules{Deny: []string{"10.0.0.1/8", "10.0.0.2/8"}}, "duplicate"},
		"in both lists":      {models.L4ClientIPRules{Allow: []string{"10.0.0.1"}, Deny: []string{"10.0.0.1/32"}}, "in both allow and deny"},
	}
	for name, tc := range rejected {
		t.Run(name, func(t *testing.T) {
			err := tc.rules.Normalize()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestL4ClientIPRules_IsEmpty(t *testing.T) {
	var none *models.L4ClientIPRules
	assert.True(t, none.IsEmpty())
	assert.True(t, (&models.L4ClientIPRules{Allow: []string{}}).IsEmpty())
	assert.False(t, (&models.L4ClientIPRules{Allow: []string{"10.0.0.0/8"}}).IsEmpty())
	assert.False(t, (&models.L4ClientIPRules{Deny: []string{"10.0.0.0/8"}}).IsEmpty())
}
