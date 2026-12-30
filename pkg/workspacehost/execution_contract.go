package workspacehost

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"
)

var errInvalidExecutionValue = errors.New("invalid execution value")

// CanonicalExecution encodes a decoded operation value, never the transport
// envelope. Callers decoding JSON must use Decoder.UseNumber to keep integers
// exact and preserve the distinction between an integer and a decimal.
func CanonicalExecution(value any) ([]byte, error) {
	var dst bytes.Buffer
	if err := writeExecution(&dst, value, 0); err != nil {
		return nil, err
	}
	return dst.Bytes(), nil
}

// ExecutionDigest is suitable for comparing a projection with a frozen
// decision. A digest alone does not authorize an operation.
func ExecutionDigest(value any) (string, error) {
	data, err := CanonicalExecution(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func writeExecution(dst *bytes.Buffer, v any, depth int) error {
	if depth > 48 {
		return errInvalidExecutionValue
	}
	const maxInteger = (1 << 53) - 1
	switch x := v.(type) {
	case nil:
		dst.WriteString("null")
	case bool:
		dst.WriteString(strconv.FormatBool(x))
	case int:
		return writeExecution(dst, int64(x), depth)
	case int64:
		if x < -maxInteger || x > maxInteger {
			return errInvalidExecutionValue
		}
		dst.WriteString(strconv.FormatInt(x, 10))
	case uint64:
		if x > math.MaxInt64 {
			return errInvalidExecutionValue
		}
		return writeExecution(dst, int64(x), depth)
	case json.Number:
		n, err := x.Int64()
		if err != nil || x.String() != strconv.FormatInt(n, 10) {
			return errInvalidExecutionValue
		}
		return writeExecution(dst, n, depth)
	case string:
		if !utf8.ValidString(x) {
			return errInvalidExecutionValue
		}
		writeExecutionString(dst, x)
	case []any:
		dst.WriteByte('[')
		for i, entry := range x {
			if i > 0 {
				dst.WriteByte(',')
			}
			if err := writeExecution(dst, entry, depth+1); err != nil {
				return err
			}
		}
		dst.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for key := range x {
			if !utf8.ValidString(key) {
				return errInvalidExecutionValue
			}
			keys = append(keys, key)
		}
		slices.SortFunc(keys, func(a, b string) int {
			return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b)))
		})
		dst.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				dst.WriteByte(',')
			}
			writeExecutionString(dst, key)
			dst.WriteByte(':')
			if err := writeExecution(dst, x[key], depth+1); err != nil {
				return err
			}
		}
		dst.WriteByte('}')
	default:
		return errInvalidExecutionValue
	}
	return nil
}

// encoding/json escapes HTML and U+2028/U+2029. The V1 wire form uses literal
// Unicode except for JSON delimiters and C0 control characters.
func writeExecutionString(dst *bytes.Buffer, s string) {
	const digits = "0123456789abcdef"
	dst.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\', '"':
			dst.WriteByte('\\')
			dst.WriteRune(r)
		case '\b':
			dst.WriteString(`\b`)
		case '\f':
			dst.WriteString(`\f`)
		case '\n':
			dst.WriteString(`\n`)
		case '\r':
			dst.WriteString(`\r`)
		case '\t':
			dst.WriteString(`\t`)
		default:
			if r < 32 {
				dst.WriteString(`\u00`)
				dst.WriteByte(digits[r>>4])
				dst.WriteByte(digits[r&15])
			} else {
				dst.WriteRune(r)
			}
		}
	}
	dst.WriteByte('"')
}

// ComputeResumeFloor returns the exact retention catch-up boundary
// (earliest_retained_seq - 1, saturating at 0) per ARCHITECTURE §6.2.
func ComputeResumeFloor(earliestRetainedSeq uint64) uint64 {
	if earliestRetainedSeq == 0 {
		return 0
	}
	return earliestRetainedSeq - 1
}

// RequiresResync reports whether a cursor afterSeq falls strictly below resumeFloor.
func RequiresResync(afterSeq, resumeFloor uint64) bool {
	return afterSeq < resumeFloor
}

// GCProtected reports whether an admission state MUST NEVER be pruned by GC.
func (s AdmissionState) GCProtected() bool {
	return s == AdmissionStateProcessing || s == AdmissionStateUnknownOutcome
}

// IsSupportedPromptEstimator validates Engine Protocol V1 estimator IDs and rejects legacy image16384.
func IsSupportedPromptEstimator(estimatorID string) bool {
	return estimatorID == AgentPromptEstimatorID
}

// TwoPartyHandshake carries the client/engine handshake claims (ARCHITECTURE §6.1).
type TwoPartyHandshake struct {
	ProtocolVersion int
	ContractDigest  string
	Capabilities    []string
	PromptEstimator string
}

// VerifyTwoPartyHandshake enforces fail-closed E15 validation before payload/model/write.
func VerifyTwoPartyHandshake(client, engine TwoPartyHandshake, expectedDigest string) error {
	if client.ProtocolVersion != AgentEngineProtocolVersion ||
		engine.ProtocolVersion != AgentEngineProtocolVersion ||
		client.ProtocolVersion != engine.ProtocolVersion {
		return errors.New("protocol_version_mismatch")
	}
	if client.ContractDigest != expectedDigest || engine.ContractDigest != expectedDigest {
		return errors.New("contract_digest_mismatch")
	}
	if !IsSupportedPromptEstimator(engine.PromptEstimator) {
		return errors.New("unsupported_prompt_estimator")
	}
	avail := make(map[string]struct{}, len(engine.Capabilities))
	for _, capName := range engine.Capabilities {
		avail[capName] = struct{}{}
	}
	for _, req := range client.Capabilities {
		if _, ok := avail[req]; !ok {
			return errors.New("missing_capability: " + req)
		}
	}
	return nil
}
