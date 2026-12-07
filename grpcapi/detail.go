package grpcapi

import (
	"crypto/rand"
	"encoding/hex"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// statusWithReason builds the status a failed call returns.
//
// domain names the service in the ErrorInfo, the reserved-domain convention
// from the Google API error model: it scopes the reason, so a client
// aggregating failures from several services can tell whose
// "invoice-not-found" it is holding (WithDomain, WithInfo).
//
// The reason travels as an ErrorInfo detail rather than inside the message,
// because the message is prose written for a person and prose gets reworded.
// A client that branches on ErrorInfo.Reason keeps working when someone
// improves the wording; a client that string-matches the message does not.
//
// ErrorInfo is google.rpc.ErrorInfo, the standard error model rather than a
// type of our own, so a generated client in any language already knows how to
// read it.
func statusWithReason(
	code codes.Code,
	message, reason, domain, requestID string,
) error {
	base := status.New(code, message)
	if reason == "" && requestID == "" {
		return base.Err()
	}

	metadata := make(map[string]string, 1)
	if requestID != "" {
		// The same id the response metadata carries, repeated here so it
		// survives in a client that only keeps the error.
		metadata["request_id"] = requestID
	}

	withDetails, err := base.WithDetails(&errdetails.ErrorInfo{
		Reason:   reason,
		Domain:   domain,
		Metadata: metadata,
	})
	if err != nil {
		// WithDetails only fails if the detail cannot be marshaled, which for
		// a constant-shaped message it cannot. Returning the status without
		// its detail is still a correct answer, and better than a panic.
		return base.Err()
	}

	return withDetails.Err()
}

// ReasonOf returns the reason slug carried by a failed call, or "" if the
// error has none. It is here so a test - and a caller written in Go - reads
// the slug the same way, rather than each digging through the details.
func ReasonOf(err error) string {
	st, ok := status.FromError(err)
	if !ok {
		return ""
	}
	for _, detail := range st.Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok {
			return info.GetReason()
		}
	}
	return ""
}

// newRequestID returns a correlation id for a call that arrived without one.
//
// Hex from crypto/rand rather than a UUID: this is an opaque log key, it is
// never parsed or stored, and giving it the shape of a UUID would invite
// someone to treat it as one.
func newRequestID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		// crypto/rand does not fail on any supported platform, and a request
		// without an id is still a request worth serving.
		return ""
	}
	return hex.EncodeToString(buf[:])
}
