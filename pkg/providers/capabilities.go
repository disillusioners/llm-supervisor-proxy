package providers

import (
	"github.com/disillusioners/llm-supervisor-proxy/pkg/bufferstore"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/toolrepair"
)

// Capability interfaces (B2 — capability widening).
//
// Right after construction the proxy attaches optional state to a provider:
// OpenCode session attribution, the debug buffer (request capture on
// failure), and the tool-call repairer. Those call sites used to assert the
// concrete type *OpenAIProvider, which a provider that EMBEDS an
// *OpenAIProvider — the Responses wire adapter — can never satisfy: the
// assertion would silently skip it and the responses lane would lose
// attribution, debug capture and non-stream tool repair.
//
// Call sites assert these interfaces instead. Both *OpenAIProvider and
// *ResponsesProvider implement them; the latter by explicit delegation to
// its embedded base's kind-checked methods (responses.go).

// SessionAttributionSetter is implemented by providers that accept the
// OpenCode-family session / User-Agent attribution.
type SessionAttributionSetter interface {
	SetSessionAttribution(SessionAttribution)
}

// DebugContextSetter is implemented by providers that save the outbound
// request to a debug buffer when an upstream call fails.
type DebugContextSetter interface {
	SetDebugContext(bufferStore *bufferstore.BufferStore, requestID string)
}

// RepairerSetter is implemented by providers that repair malformed tool-call
// arguments in assembled responses.
type RepairerSetter interface {
	SetRepairer(repairer *toolrepair.Repairer, callback toolrepair.RepairEventCallback)
}

// ChatToResponsesConverter is implemented by providers that reach the
// Responses API through a chat→Responses conversion (D5, dual-wire-upstream).
type ChatToResponsesConverter interface {
	ChatToResponsesConverter() bool
}

// Compile-time proof that both provider implementations carry the
// capabilities.
var (
	_ SessionAttributionSetter = (*OpenAIProvider)(nil)
	_ DebugContextSetter       = (*OpenAIProvider)(nil)
	_ RepairerSetter           = (*OpenAIProvider)(nil)
	_ ChatToResponsesConverter = (*OpenAIProvider)(nil)

	_ SessionAttributionSetter = (*ResponsesProvider)(nil)
	_ DebugContextSetter       = (*ResponsesProvider)(nil)
	_ RepairerSetter           = (*ResponsesProvider)(nil)
	_ ChatToResponsesConverter = (*ResponsesProvider)(nil)

	_ openCodeAttributionAttacher = (*OpenAIProvider)(nil)
	_ openCodeAttributionAttacher = (*ResponsesProvider)(nil)
)
