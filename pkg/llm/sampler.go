package llm

// SamplerParams holds llama-server sampling overrides applied to a ChatRequest.
// Nil fields are omitted so the server keeps its own defaults.
type SamplerParams struct {
	Temperature      *float64
	TopK             *int
	TopP             *float64
	MinP             *float64
	RepeatPenalty    *float64
	RepeatLastN      *int
	PresencePenalty  *float64
	FrequencyPenalty *float64
	DryMultiplier    *float64
	DryBase          *float64
	DryAllowedLength *int
	// DryPenaltyLastN must be positive; llama-server rejects negative values.
	DryPenaltyLastN *int
}

func ptr[T any](v T) *T { return &v }

// ApplySampler copies any non-nil fields from s onto r.
func (r *ChatRequest) ApplySampler(s SamplerParams) {
	if s.Temperature != nil {
		r.Temperature = ptr(*s.Temperature)
	}
	if s.TopK != nil {
		r.TopK = ptr(*s.TopK)
	}
	if s.TopP != nil {
		r.TopP = ptr(*s.TopP)
	}
	if s.MinP != nil {
		r.MinP = ptr(*s.MinP)
	}
	if s.RepeatPenalty != nil {
		r.RepeatPenalty = ptr(*s.RepeatPenalty)
	}
	if s.RepeatLastN != nil {
		r.RepeatLastN = ptr(*s.RepeatLastN)
	}
	if s.PresencePenalty != nil {
		r.PresencePenalty = ptr(*s.PresencePenalty)
	}
	if s.FrequencyPenalty != nil {
		r.FrequencyPenalty = ptr(*s.FrequencyPenalty)
	}
	if s.DryMultiplier != nil {
		r.DryMultiplier = ptr(*s.DryMultiplier)
	}
	if s.DryBase != nil {
		r.DryBase = ptr(*s.DryBase)
	}
	if s.DryAllowedLength != nil {
		r.DryAllowedLength = ptr(*s.DryAllowedLength)
	}
	if s.DryPenaltyLastN != nil {
		r.DryPenaltyLastN = ptr(*s.DryPenaltyLastN)
	}
}

// SamplerCharacter returns sampling settings for solo character roleplay replies.
func SamplerCharacter() SamplerParams {
	return SamplerParams{
		Temperature:      ptr(0.85),
		TopK:             ptr(0),
		TopP:             ptr(0.95),
		MinP:             ptr(0.05),
		RepeatPenalty:    ptr(1.0),
		PresencePenalty:  ptr(0.5),
		FrequencyPenalty: ptr(0.0),
		DryMultiplier:    ptr(0.5),
		DryBase:          ptr(1.75),
		DryAllowedLength: ptr(3),
		DryPenaltyLastN:  ptr(1024),
	}
}

// SamplerDialogue returns sampling settings for multi-character dialogue turns.
func SamplerDialogue() SamplerParams {
	return SamplerParams{
		Temperature:      ptr(0.80),
		TopK:             ptr(40),
		TopP:             ptr(0.95),
		MinP:             ptr(0.05),
		RepeatPenalty:    ptr(1.0),
		PresencePenalty:  ptr(0.3),
		FrequencyPenalty: ptr(0.0),
		DryMultiplier:    ptr(0.5),
		DryBase:          ptr(1.75),
		DryAllowedLength: ptr(3),
		DryPenaltyLastN:  ptr(1024),
	}
}

// SamplerCharAssist returns sampling settings for character assistant generation
// and tool-calling turns at the given temperature.
func SamplerCharAssist(temperature float64) SamplerParams {
	return SamplerParams{
		Temperature:      ptr(temperature),
		TopK:             ptr(40),
		TopP:             ptr(0.95),
		MinP:             ptr(0.05),
		RepeatPenalty:    ptr(1.0),
		PresencePenalty:  ptr(0.3),
		FrequencyPenalty: ptr(0.0),
		DryMultiplier:    ptr(0.5),
		DryBase:          ptr(1.75),
		DryAllowedLength: ptr(3),
		DryPenaltyLastN:  ptr(1024),
	}
}

// SamplerDeterministic returns greedy sampling settings with all repetition
// penalties disabled.
func SamplerDeterministic() SamplerParams {
	return SamplerParams{
		Temperature:      ptr(0.0),
		RepeatPenalty:    ptr(1.0),
		PresencePenalty:  ptr(0.0),
		FrequencyPenalty: ptr(0.0),
		DryMultiplier:    ptr(0.0),
	}
}
