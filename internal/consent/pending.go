package consent

// Phase is the last durable step of a consent credential rotation. Every
// non-empty phase is recovered before normal operation resumes.
type Phase string

const (
	PhaseWriteAhead Phase = "write_ahead"
	PhaseConfig     Phase = "config"
	PhaseRendered   Phase = "rendered"
	PhaseStarted    Phase = "started"
	PhaseState      Phase = "state"
	PhaseHealthy    Phase = "healthy"
	PhaseVerified   Phase = "verified"
	PhaseCleared    Phase = "cleared"
)

// LLMScope is the complete non-secret LLM configuration restored after an
// interrupted rotation. It mirrors config.LLM without importing config.
type LLMScope struct {
	Provider        string  `toml:"provider" json:"provider"`
	Model           string  `toml:"model" json:"model"`
	BaseURL         string  `toml:"base_url" json:"base_url"`
	ReasoningEffort string  `toml:"reasoning_effort,omitempty" json:"reasoning_effort,omitempty"`
	PriceInput      float64 `toml:"price_input" json:"price_input"`
	PriceCached     float64 `toml:"price_cached" json:"price_cached"`
	PriceOutput     float64 `toml:"price_output" json:"price_output"`
	Currency        string  `toml:"currency" json:"currency"`
}

// PendingRotation is the write-ahead journal in secrets.toml. The previous
// server key is secret: TOML persists it for recovery, while JSON omit it.
type PendingRotation struct {
	ID              string   `toml:"id" json:"id"`
	Phase           Phase    `toml:"phase" json:"phase"`
	PreviousLLM     LLMScope `toml:"previous_llm" json:"previous_llm"`
	NextLLM         LLMScope `toml:"next_llm" json:"next_llm"`
	PreviousConsent *Record  `toml:"previous_consent,omitempty" json:"previous_consent,omitempty"`
	NextConsent     *Record  `toml:"next_consent,omitempty" json:"next_consent,omitempty"`
	PreviousHostID  string   `toml:"previous_host_id,omitempty" json:"previous_host_id,omitempty"`
	NextHostID      string   `toml:"next_host_id,omitempty" json:"next_host_id,omitempty"`
	Recovering      bool     `toml:"recovering,omitempty" json:"recovering,omitempty"`
	PreviousAPIKey  string   `toml:"previous_api_key,omitempty" json:"-"`
}

// NewRotationID returns a random 128-bit rotation journal id.
func NewRotationID() (string, error) { return randomID() }
