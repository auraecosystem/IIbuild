package rules

// Target is an instance of a rule.
type Target struct {
	rule  *Rule
	label *Label
	// map from provider.Kind() to provider
	providers map[string]Provider
}
