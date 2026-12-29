package domain

// AgentSelection distinguishes all agents from an exact agent, including an empty login.
type AgentSelection struct {
	present bool
	value   string
}

func AllAgents() AgentSelection { return AgentSelection{} }

func ExactAgent(value string) AgentSelection {
	return AgentSelection{present: true, value: value}
}

func (selection AgentSelection) Present() bool { return selection.present }

func (selection AgentSelection) Value() string { return selection.value }

// AgentSalesValue contains one returned agent bucket's count and rounded premium amount.
type AgentSalesValue struct {
	policiesCount int64
	premiumAmount RoundedPremiumAmount
}

func NewAgentSalesValue(
	policiesCount int64,
	premiumAmount RoundedPremiumAmount,
) (AgentSalesValue, error) {
	if policiesCount < 0 {
		return AgentSalesValue{}, ErrNegativePolicyCount
	}
	return AgentSalesValue{policiesCount: policiesCount, premiumAmount: premiumAmount}, nil
}

func (value AgentSalesValue) PoliciesCount() int64 { return value.policiesCount }

func (value AgentSalesValue) PremiumAmount() RoundedPremiumAmount { return value.premiumAmount }

// AgentSales associates one returned Elasticsearch bucket with its exact agent key.
type AgentSales struct {
	AgentLogin string
	Value      AgentSalesValue
}
