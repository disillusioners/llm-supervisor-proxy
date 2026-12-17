package toolcall

import (
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/toolrepair"
)

// Constants for tool call limits to prevent memory exhaustion
const (
	// MaxToolCallsPerStream limits the number of tool calls per streaming response
	// to prevent memory exhaustion from malicious or buggy upstreams
	MaxToolCallsPerStream = 100

	// MaxToolCallIndex limits the maximum index value to prevent sparse array attacks
	MaxToolCallIndex = 99
)

// RepairStats tracks repair statistics for the buffer
type RepairStats struct {
	Attempted  int
	Successful int
	Failed     int
}

// ToolCallBuilder accumulates fragments for a single tool call.
type ToolCallBuilder struct {
	ID         string
	Type       string
	Name       string
	Arguments  strings.Builder
	hasEmitted bool
}

// ToolCallBuffer buffers tool call fragments until complete JSON is formed.
// It sits between the normalizer and the stream buffer, intercepting tool call
// chunks and emitting them only when the arguments form valid JSON.
// When configured with a repairer, it will attempt to repair malformed JSON
// before emitting complete tool calls.
type ToolCallBuffer struct {
	mu        sync.Mutex
	builders  map[int]*ToolCallBuilder
	totalSize int64
	maxSize   int64
	modelID   string
	requestID string

	// Tool repair integration
	repairConfig *toolrepair.Config
	repairer     *toolrepair.Repairer
	repairStats  RepairStats

	// streamingStrategy controls repair behavior for streaming
	// "library_only" avoids LLM-based repair to prevent latency
	streamingStrategy string
}

// NewToolCallBuffer creates a new tool call buffer.
// If maxSize is <= 0, defaults to 1MB.
func NewToolCallBuffer(maxSize int64, modelID, requestID string) *ToolCallBuffer {
	if maxSize <= 0 {
		maxSize = 1024 * 1024 // Default 1MB
	}
	return &ToolCallBuffer{
		builders:          make(map[int]*ToolCallBuilder),
		maxSize:           maxSize,
		modelID:           modelID,
		requestID:         requestID,
		streamingStrategy: "library_only", // Default for streaming
	}
}

// NewToolCallBufferWithRepair creates a buffer with repair capabilities.
// If repairConfig is nil or disabled, behaves like NewToolCallBuffer.
//
// NOTE: LLM-based repair (FixerModel) is intentionally NOT enabled here.
// The Fixer would need to be created and set via repairer.SetFixer(), but
// this is disabled for streaming to avoid latency from LLM round-trips.
// Only library-based strategies (extract_json, library_repair, etc.) are used.
// See pkg/toolrepair/fixer.go for the LLM fixer implementation if needed in future.
func NewToolCallBufferWithRepair(maxSize int64, modelID, requestID string, repairConfig *toolrepair.Config) *ToolCallBuffer {
	b := NewToolCallBuffer(maxSize, modelID, requestID)
	if repairConfig != nil && repairConfig.Enabled {
		b.repairConfig = repairConfig
		b.repairer = toolrepair.NewRepairer(repairConfig)
		// LLM fixer intentionally NOT set - see comment above
	}
	return b
}

// ProcessChunk processes a normalized SSE chunk.
// Returns: chunks to emit (may be empty if buffering, or multiple if flushing).
// - Non-tool-call chunks pass through immediately
// - Tool call fragments are buffered until they form valid JSON
// - Complete tool calls are emitted immediately (repaired if needed)
func (b *ToolCallBuffer) ProcessChunk(line []byte) [][]byte {
	lineStr := strings.TrimSpace(string(line))

	// Skip empty lines and [DONE] markers - pass through
	if lineStr == "" || lineStr == "data: [DONE]" || lineStr == "[DONE]" {
		return [][]byte{line}
	}

	// Strip "data: " prefix if present
	data := line
	hasPrefix := strings.HasPrefix(lineStr, "data: ")
	if hasPrefix {
		data = []byte(strings.TrimPrefix(lineStr, "data: "))
	}

	// Try to parse as JSON
	var chunk map[string]interface{}
	if err := json.Unmarshal(data, &chunk); err != nil {
		// Not valid JSON, pass through
		return [][]byte{line}
	}

	// Check if this chunk has tool_calls
	choices, ok := chunk["choices"].([]interface{})
	if !ok || len(choices) == 0 {
		return [][]byte{line} // No choices, pass through
	}

	choice, ok := choices[0].(map[string]interface{})
	if !ok {
		return [][]byte{line}
	}

	delta, ok := choice["delta"].(map[string]interface{})
	if !ok {
		return [][]byte{line}
	}

	toolCalls, ok := delta["tool_calls"].([]interface{})
	if !ok || len(toolCalls) == 0 {
		return [][]byte{line} // No tool calls, pass through
	}

	// This chunk has tool calls - buffer them
	return b.processToolCallChunk(toolCalls, hasPrefix)
}

// processToolCallChunk buffers tool call fragments and returns complete chunks.
// It accumulates fragments by index and emits when arguments form valid JSON.
func (b *ToolCallBuffer) processToolCallChunk(toolCalls []interface{}, hasPrefix bool) [][]byte {
	b.mu.Lock()

	var chunks [][]byte
	var toEmit []emitRequest

	for _, tc := range toolCalls {
		tcMap, ok := tc.(map[string]interface{})
		if !ok {
			continue
		}

		// Get index (default to 0 if missing)
		index, ok := tcMap["index"].(float64)
		if !ok {
			index = 0
		}
		idx := int(index)

		// Index bounds validation - prevent invalid indices
		if idx < 0 || idx > MaxToolCallIndex {
			continue // Skip invalid indices
		}

		// Limit total number of tool calls per stream
		if len(b.builders) >= MaxToolCallsPerStream {
			continue // Skip if too many tool calls
		}

		// Get or create builder
		builder, exists := b.builders[idx]
		if !exists {
			builder = &ToolCallBuilder{}
			b.builders[idx] = builder
		}

		// Accumulate metadata
		if id, ok := tcMap["id"].(string); ok && id != "" {
			builder.ID = id
		}
		if typ, ok := tcMap["type"].(string); ok && typ != "" {
			builder.Type = typ
		}

		// Accumulate function details
		if fn, ok := tcMap["function"].(map[string]interface{}); ok {
			if name, ok := fn["name"].(string); ok && name != "" {
				builder.Name = name
			}
			if args, ok := fn["arguments"].(string); ok {
				// Check size limit
				if b.totalSize+int64(len(args)) > b.maxSize {
					// Buffer overflow - emit what we have BEFORE resetting
					if !builder.hasEmitted && builder.Arguments.Len() > 0 {
						argsCopy := builder.Arguments.String()
						toEmit = append(toEmit, emitRequest{idx: idx, args: argsCopy, builder: builder})
						builder.hasEmitted = true
					}
					// Reset builder for this index to accept new data
					b.builders[idx] = &ToolCallBuilder{}
					builder = b.builders[idx]
					// Fall through to add the current fragment
				}
				builder.Arguments.WriteString(args)
				b.totalSize += int64(len(args))
			}
		}

		// Check if this tool call is now complete (valid JSON)
		if b.isCompleteLocked(idx) && !builder.hasEmitted {
			argsCopy := builder.Arguments.String()
			toEmit = append(toEmit, emitRequest{idx: idx, args: argsCopy, builder: builder})
		}
	}

	b.mu.Unlock()

	// Emit complete tool calls OUTSIDE the mutex lock
	// This is critical - repair operations can be slow
	for _, req := range toEmit {
		chunk := b.emitToolCall(req.idx, req.args, req.builder)
		b.mu.Lock()
		req.builder.hasEmitted = true
		b.mu.Unlock()
		if chunk == nil {
			// Dropped (empty id) — see emitToolCall. The slot is still
			// marked emitted so it is never retried.
			continue
		}
		chunks = append(chunks, chunk)
	}

	return chunks
}

// emitRequest holds data needed for emission outside the mutex lock
type emitRequest struct {
	idx     int
	args    string
	builder *ToolCallBuilder
}

// isCompleteLocked checks if tool call arguments form valid JSON.
//
// A tool call is COMPLETE only when its arguments are a JSON OBJECT or
// ARRAY — the two shapes an OpenAI-compatible upstream can bind to a
// function call. A bare scalar ("475075", "true", "\"x\"", null) IS
// valid JSON but is NOT a complete argument set: in a delta stream such
// a value is almost always a FRAGMENT of a longer one (an instance UUID
// split mid-token, a number split across two chunks) that happens to
// parse on its own. Declaring it complete emitted a premature,
// TRUNCATED tool_call — the phantom-tool_call class behind MiniMax's
// `tool call result does not follow tool call (2013)`.
//
// Must be called with b.mu held.
func (b *ToolCallBuffer) isCompleteLocked(idx int) bool {
	builder, exists := b.builders[idx]
	if !exists {
		return false
	}

	args := builder.Arguments.String()
	if args == "" {
		return false
	}

	// O-1 (toolcall-buffer-integrity): an ID-LESS slot is never complete
	// during streaming. The args-before-id delta ordering otherwise
	// completes the call, emits it through emitToolCall, is DROPPED by
	// the empty-id guard and is marked hasEmitted — a REAL call lost with
	// nothing on the wire and nothing emitted, ever. Waiting for the id
	// keeps the call alive until its identity arrives; an id-less slot is
	// dropped only at Flush/overflow (the Guard-2 paths). Wire-identical
	// for every id-first stream (the id always precedes the arguments on
	// the OpenAI/MiniMax wire).
	if builder.ID == "" {
		return false
	}

	var js interface{}
	if err := json.Unmarshal([]byte(args), &js); err != nil {
		return false
	}
	switch js.(type) {
	case map[string]interface{}, []interface{}:
		return true
	default:
		// Scalar root (number / string / bool / null) — a fragment, not
		// a complete argument set. NEVER declare it complete.
		return false
	}
}

// emitToolCall creates a complete SSE chunk for a tool call.
//
// EMPTY-ID GUARD: a tool call whose id is empty is NEVER emitted — the
// id is what pairs a declared call with its tool result, and an id-less
// call cannot be paired (the receiving client either skips it or pairs
// it under a falsy key, so the declared-call count and the result count
// diverge). Declaring a call the client will never satisfy is exactly
// the `tool call result does not follow tool call (2013)` /
// `duplicate tool_call id:  (2013)` failure class this guard exists to
// stop — the proxy has no way to know which upstream call a fragment
// belongs to (the builders are keyed by index alone), so an id-less slot
// is DROPPED rather than emitted with a blank id.
//
// Returns nil when the slot is dropped; callers MUST skip nil chunks.
//
// This is called OUTSIDE the mutex lock to allow slow repair operations.
func (b *ToolCallBuffer) emitToolCall(idx int, args string, builder *ToolCallBuilder) []byte {
	if builder.ID == "" {
		log.Printf("[TOOL-BUFFER] dropping tool_call[%d]: empty id (unpairable call) model=%s request=%s", idx, b.modelID, b.requestID)
		return nil
	}

	// Repair arguments if needed - OUTSIDE mutex lock
	if b.repairer != nil && args != "" {
		// Check if already valid JSON
		var js interface{}
		if json.Unmarshal([]byte(args), &js) != nil {
			// Not valid JSON - attempt repair
			b.repairStats.Attempted++

			result := b.repairer.RepairArguments(args, builder.Name)
			if result.Success {
				args = result.Repaired
				b.repairStats.Successful++
				log.Printf("[TOOL-BUFFER] Repaired tool_call[%d] arguments during streaming (tool: %s)", idx, builder.Name)
			} else {
				b.repairStats.Failed++
				log.Printf("[WARN] Tool repair failed for tool_call[%d] (tool: %s), emitting original", idx, builder.Name)
			}
		}
	}

	chunk := map[string]interface{}{
		"id":      fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano()),
		"object":  "chat.completion.chunk",
		"created": time.Now().Unix(),
		"model":   b.modelID,
		"choices": []map[string]interface{}{
			{
				"index": 0,
				"delta": map[string]interface{}{
					"tool_calls": []map[string]interface{}{
						{
							"index": idx,
							"id":    builder.ID,
							"type":  builder.Type,
							"function": map[string]interface{}{
								"name":      builder.Name,
								"arguments": args,
							},
						},
					},
				},
			},
		},
	}

	data, _ := json.Marshal(chunk)
	// Add trailing newlines for proper SSE format (data: <json>\n\n)
	return []byte("data: " + string(data) + "\n\n")
}

// Flush emits all remaining buffered tool calls (called on stream end).
// This ensures that even incomplete tool calls are emitted at stream end.
func (b *ToolCallBuffer) Flush() [][]byte {
	b.mu.Lock()

	// Get sorted indices for consistent ordering
	indices := make([]int, 0, len(b.builders))
	for idx := range b.builders {
		indices = append(indices, idx)
	}
	sort.Ints(indices)

	// Collect data for emission
	var toEmit []emitRequest
	for _, idx := range indices {
		builder := b.builders[idx]
		if !builder.hasEmitted {
			argsCopy := builder.Arguments.String()
			toEmit = append(toEmit, emitRequest{idx: idx, args: argsCopy, builder: builder})
		}
	}

	b.mu.Unlock()

	// Emit outside mutex lock
	var chunks [][]byte
	for _, req := range toEmit {
		chunk := b.emitToolCall(req.idx, req.args, req.builder)
		b.mu.Lock()
		req.builder.hasEmitted = true
		b.mu.Unlock()
		if chunk == nil {
			// Dropped (empty id) — see emitToolCall.
			continue
		}
		chunks = append(chunks, chunk)
	}

	return chunks
}

// GetRepairStats returns the repair statistics.
// Thread-safe.
func (b *ToolCallBuffer) GetRepairStats() RepairStats {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.repairStats
}

// HasRepairer returns true if this buffer has repair capabilities.
func (b *ToolCallBuffer) HasRepairer() bool {
	return b.repairer != nil
}
