package modelcard

// Card describes capabilities and token limits for one canonical model or family rule.
type Card struct {
	ID                     string   `json:"id"`
	DisplayName            string   `json:"displayName"`
	Family                 string   `json:"family"`
	Aliases                []string `json:"aliases,omitempty"`
	Prefixes               []string `json:"prefixes,omitempty"`
	ContextWindow          int      `json:"contextWindow"`
	MaxOutputTokens        int      `json:"maxOutputTokens"`
	Vision                 bool     `json:"vision"`
	Reasoning              bool     `json:"reasoning"`
	ReasoningEfforts       []string `json:"reasoningEfforts,omitempty"`
	DefaultReasoningEffort string   `json:"defaultReasoningEffort,omitempty"`
	SupportsPriceGuard272K bool     `json:"supportsPriceGuard272K,omitempty"`
}

// Snapshot holds a validated set of embedded or remotely refreshed model cards.
type Snapshot struct {
	SchemaVersion int    `json:"schemaVersion"`
	UpdatedAt     string `json:"updatedAt,omitempty"`
	Source        string `json:"source,omitempty"`
	Cards         []Card `json:"cards"`
}

// LookupResult summarizes how a user-supplied model string resolved to a Card.
type LookupResult struct {
	Matched        bool   `json:"matched"`
	MatchKind      string `json:"matchKind,omitempty"`
	NormalizedSlug string `json:"normalizedSlug"`
	Card           Card   `json:"card"`
}

// RefreshResult reports the outcome of fetching remote model cards.
type RefreshResult struct {
	Updated   bool   `json:"updated"`
	Source    string `json:"source"`
	UpdatedAt string `json:"updatedAt,omitempty"`
	Count     int    `json:"count"`
}
