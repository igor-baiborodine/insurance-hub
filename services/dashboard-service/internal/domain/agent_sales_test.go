package domain_test

import (
	"errors"
	"testing"

	"github.com/igor-baiborodine/insurance-hub/services/dashboard-service/internal/domain"
)

func TestAgentSelection_PreservesPresenceAndExactValue(t *testing.T) {
	tests := []struct {
		name        string
		selection   domain.AgentSelection
		wantPresent bool
		wantValue   string
	}{
		{name: "all agents", selection: domain.AllAgents()},
		{name: "exact empty agent", selection: domain.ExactAgent(""), wantPresent: true},
		{
			name: "exact agent bytes", selection: domain.ExactAgent(" Agent.Smith "),
			wantPresent: true, wantValue: " Agent.Smith ",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// when
			present, value := test.selection.Present(), test.selection.Value()

			// then
			if present != test.wantPresent || value != test.wantValue {
				t.Fatalf(
					"selection = (%t, %q), want (%t, %q)",
					present,
					value,
					test.wantPresent,
					test.wantValue,
				)
			}
		})
	}
}

func TestNewAgentSalesValue_RejectsNegativeCount(t *testing.T) {
	// given
	amount, err := domain.RoundPremiumAmount(0)
	if err != nil {
		t.Fatal(err)
	}

	// when
	_, err = domain.NewAgentSalesValue(-1, amount)

	// then
	if !errors.Is(err, domain.ErrNegativePolicyCount) {
		t.Fatalf("NewAgentSalesValue() error = %v", err)
	}
}
