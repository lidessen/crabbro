package api

import "time"

// RequestID is the stable identifier for a captured HTTP exchange.
type RequestID string

// Request represents a single captured HTTP exchange (request + response).
//
// In-flight requests omit CompletedAt, Status, and all response fields.
// CONNECT tunnels produce a minimal record: Method="CONNECT", Scheme="https",
// Host="target:port", Path="", Status=200 on success.
type Request struct {
	ID                         RequestID          `json:"id"`
	StartedAt                  time.Time          `json:"startedAt"`
	CompletedAt                *time.Time         `json:"completedAt,omitempty"`
	Method                     string             `json:"method"`
	Scheme                     string             `json:"scheme"`
	Host                       string             `json:"host"`
	Path                       string             `json:"path"`
	Query                      string             `json:"query"`
	URL                        string             `json:"url"`
	RequestHeaders             Headers            `json:"requestHeaders"`
	RequestBodyRef             BodyRef            `json:"requestBodyRef,omitempty"`
	Status                     int                `json:"status,omitempty"`
	ResponseHeaders            Headers            `json:"responseHeaders,omitempty"`
	ResponseBodyRef            BodyRef            `json:"responseBodyRef,omitempty"`
	DurationMs                 int64              `json:"durationMs,omitempty"`
	ClientAddr                 string             `json:"clientAddr"`
	RuleTrace                  []RuleTrace        `json:"ruleTrace,omitempty"`
	WebSocketMessages          []WebSocketMessage `json:"webSocketMessages,omitempty"`
	WebSocketMessagesTruncated bool               `json:"webSocketMessagesTruncated,omitempty"`
	Tags                       []string           `json:"tags,omitempty"`

	// Intercepted is true when the request was MITM-decrypted (as opposed to a
	// raw TCP CONNECT tunnel passthrough).
	Intercepted bool `json:"intercepted,omitempty"`

	// TunnelID is the parent CONNECT tunnel for a decrypted HTTP exchange.
	TunnelID RequestID `json:"tunnelId,omitempty"`
	// SessionID is the recording session that was active when this exchange was captured.
	SessionID string `json:"sessionId,omitempty"`

	// OriginalURL is the URL as the client sent it. EffectiveURL is the URL
	// after rule patches. URL remains the original client URL so agents can
	// find the request they sent.
	OriginalURL  string `json:"originalURL,omitempty"`
	EffectiveURL string `json:"effectiveURL,omitempty"`

	// Repeated header values. RequestHeaders / ResponseHeaders keep a
	// compatibility map (joined values, except Set-Cookie which keeps the
	// first value so cookies are not comma-joined).
	RequestHeaderList  []HeaderField `json:"requestHeaderList,omitempty"`
	ResponseHeaderList []HeaderField `json:"responseHeaderList,omitempty"`

	RequestBodyBytes      int64 `json:"requestBodyBytes,omitempty"`
	RequestBodyTruncated  bool  `json:"requestBodyTruncated,omitempty"`
	ResponseBodyBytes     int64 `json:"responseBodyBytes,omitempty"`
	ResponseBodyTruncated bool  `json:"responseBodyTruncated,omitempty"`

	FailureStage     string `json:"failureStage,omitempty"`
	PolicyGeneration uint64 `json:"policyGeneration,omitempty"`
	RuleGeneration   uint64 `json:"ruleGeneration,omitempty"`

	// Hidden is set when the current scope or a durable list hides this exchange
	// from the default list. The bytes were still forwarded and rules still ran.
	Hidden       bool     `json:"hidden,omitempty"`
	HiddenReason []string `json:"hiddenReason,omitempty"`

	// Attribution is filled when the proxy can name a source, page, or resource type.
	Attribution *Attribution `json:"attribution,omitempty"`

	// Kind identifies the data plane that produced this exchange ("proxy" or "gateway").
	Kind string `json:"kind"`

	// Gateway is populated when Kind == "gateway".
	Gateway *GatewayTrace `json:"gateway,omitempty"`

	// OffloadAttempts records the proxy rules that attempted gateway offload.
	OffloadAttempts []OffloadAttempt `json:"offloadAttempts,omitempty"`
}

type OffloadOutcome string

const (
	OffloadForwarded OffloadOutcome = "forwarded"
	OffloadFallback  OffloadOutcome = "fallback"
	OffloadFailed    OffloadOutcome = "failed"
)

// OffloadAttempt carries rule identity and outcome without source request data.
type OffloadAttempt struct {
	RuleID  RuleID         `json:"ruleId"`
	Outcome OffloadOutcome `json:"outcome"`
}

// WebSocketMessage is a bounded, redacted observation of one logical message.
type WebSocketMessage struct {
	Direction      string      `json:"direction"`
	Opcode         string      `json:"opcode"`
	PayloadPreview string      `json:"payloadPreview"`
	PayloadBytes   int         `json:"payloadBytes"`
	Truncated      bool        `json:"truncated,omitempty"`
	Dropped        bool        `json:"dropped,omitempty"`
	RuleTrace      []RuleTrace `json:"ruleTrace,omitempty"`
}

// Attribution identifies where a captured exchange came from.
type Attribution struct {
	SourceID      string `json:"sourceId,omitempty"`
	PageID        string `json:"pageId,omitempty"`
	InitiatorURL  string `json:"initiatorUrl,omitempty"`
	ResourceType  string `json:"resourceType,omitempty"`
	Confidence    string `json:"confidence,omitempty"`
	App           string `json:"app,omitempty"`
	ClientID      string `json:"clientId,omitempty"`
	ClientName    string `json:"clientName,omitempty"`
	ClientVersion string `json:"clientVersion,omitempty"`
	PID           int    `json:"pid,omitempty"`
	HelperPID     int    `json:"helperPid,omitempty"`
	Executable    string `json:"executable,omitempty"`
	Kind          string `json:"kind,omitempty"`
	Origin        string `json:"origin,omitempty"`
	PageURL       string `json:"pageUrl,omitempty"`
}

// HeaderField is one header name and every value received for it, in order.
type HeaderField struct {
	Name   string   `json:"name"`
	Values []string `json:"values"`
}

// Headers is a map of header name to its first value.
type Headers map[string]string

// BodyRef is a reference key into the body cache. A zero value or empty string
// means no body is available (e.g. CONNECT tunnel, evicted from cache).
type BodyRef string
