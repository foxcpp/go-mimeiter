// Package mimeiter iterates over the MIME structure of a message read from a
// plain io.Reader, without seeking, without buffering whole parts, and without
// disturbing the byte stream it reports on.
//
// # Frame model
//
// One Iter serves an arbitrarily nested message. Multiparts are entered with
// EnterMultipart and left with ExitMultipart; each entered frame makes the
// iterator read the prologue before the first part:
//
//	prologue -> NextPart -> part -> NextPart -> ... -> NextPart(Final) -> epilogue
//
// NextPart discards whatever remains of the current section, consumes the
// delimiter and reports it. A line is recognized as a delimiter only when
// every RFC 2046 §5.1.1 requirement holds: it starts at a line boundary, the
// boundary matches exactly, and it is followed by optional linear whitespace
// and then a line break, or by "--" for a close-delimiter. Anything else is
// body.
//
// Read returns io.EOF at the end of each section. Inside a frame, Read returns
// io.EOF at the delimiter without consuming it, so the caller must call
// NextPart to advance. In an epilogue the iterator continues under the
// enclosing frame's boundary, so an epilogue ends where the parent part ends.
// The outermost epilogue and the root body end at io.EOF.
//
// message/rfc822 and message/global need no dedicated calls: read the MIME
// header, call ReadHeader again for the embedded message's own header, then
// EnterMultipart on the inner boundary. The embedded body is bounded by the
// enclosing multipart delimiter, and Offset stays contiguous throughout.
//
// # Headers
//
// Header parsing is delegated to github.com/emersion/go-message/textproto,
// whose round-trip already preserves field order, whitespace and folding.
// ReadHeader therefore returns a textproto.Header and consumes exactly one
// header block from the current position.
//
// ReadHeader is repeatable and optional. It is a convenience: calling Read on
// a section without reading its header first emits the header bytes as
// ordinary content. Since the iterator cannot know the content type, the
// caller owns how many header blocks a section has — calling ReadHeader over
// body bytes consumes them as a header.
//
// RawHeader returns the block consumed by the most recent ReadHeader call,
// verbatim, including the terminating blank line. Unlike textproto.WriteHeader,
// which re-emits line breaks as CRLF, RawHeader keeps the input's line endings,
// so an LF-only header round-trips byte for byte.
//
// # Byte accounting
//
// Offset reports how many bytes the iterator has consumed from the input,
// counting both content it emitted and framing it consumed on the caller's
// behalf. Lines counts CRLF pairs in that same byte stream, so LF-only input
// reports zero lines while Offset still advances. Both counters are
// independent of how the caller chunks its reads.
//
// Scanning a delimiter line up to WithMaxDelimiterLineSize bytes bounds the
// framing. The limit also sizes the iterator's buffer, because classification
// uses bufio.Reader.Peek and Peek cannot see past the buffer; a caller-supplied
// buffer smaller than the limit is rejected with ErrInvalidLimit.
//
// # Reconstruction
//
// Concatenating the prologue, then for each part its RawDelimiter, RawHeader
// and body bytes, then the final RawDelimiter and the epilogue, reproduces the
// input exactly for RFC-conforming messages:
//
//	prologue || RawDelimiter1 || RawHeader1 || body1 || ... || epilogue == input
//
// Every byte is accounted for, so no byte is synthesised. This requires
// draining each section: a section whose body is skipped contributes its
// framing but not the skipped bytes, and NextPart reports the discarded
// framing so the caller can still account for delimiters.
//
// Both RawHeader and PartBegin.RawDelimiter return scratch slices that reuse
// iterator-owned storage. RawHeader is valid until the next ReadHeader,
// NextPart or Reset; PartBegin.RawDelimiter is valid until the next NextPart,
// ExitMultipart, ReadHeader or Reset. Copy them to keep them.
//
// # Generation
//
// This package does not write. For generating, textproto.MultipartWriter
// covers the structure: SetBoundary accepts 1..70 RFC 2046 bchars, a prologue
// can be written before the first CreatePart, and an epilogue after Close. The
// exception is transport-padding, which a conforming receiver must accept but
// the writer cannot emit; byte-identical replay of an existing message is done
// by re-emitting the reported spans instead.
//
// # Unscannable bodies
//
// A multipart/* or message/rfc822 body encoded with base64 or quoted-printable
// cannot be split by this package, because its delimiters are not present in
// the encoded stream. RFC 2045 restricts those types to 7bit, 8bit and binary,
// but a message in the wild may still do it; the caller must decode the part
// before descending rather than relying on the iterator to find structure that
// is not there.
package mimeiter
