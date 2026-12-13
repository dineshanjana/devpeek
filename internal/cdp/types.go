package cdp

// Protocol types for the subset of CDP that Devpeek uses. Field names follow
// https://chromedevtools.github.io/devtools-protocol/ exactly.

// ---- Target ----

type TargetInfo struct {
	TargetID         string `json:"targetId"`
	Type             string `json:"type"`
	Title            string `json:"title"`
	URL              string `json:"url"`
	Attached         bool   `json:"attached"`
	OpenerID         string `json:"openerId,omitempty"`
	BrowserContextID string `json:"browserContextId,omitempty"`
}

type AttachedToTarget struct {
	SessionID          string     `json:"sessionId"`
	TargetInfo         TargetInfo `json:"targetInfo"`
	WaitingForDebugger bool       `json:"waitingForDebugger"`
}

type DetachedFromTarget struct {
	SessionID string `json:"sessionId"`
	TargetID  string `json:"targetId"`
}

type TargetInfoChanged struct {
	TargetInfo TargetInfo `json:"targetInfo"`
}

type TargetCreated struct {
	TargetInfo TargetInfo `json:"targetInfo"`
}

type TargetDestroyed struct {
	TargetID string `json:"targetId"`
}

// ---- Runtime ----

type CallFrame struct {
	FunctionName string `json:"functionName"`
	ScriptID     string `json:"scriptId"`
	URL          string `json:"url"`
	LineNumber   int    `json:"lineNumber"`   // 0-based
	ColumnNumber int    `json:"columnNumber"` // 0-based
}

type StackTrace struct {
	Description string      `json:"description,omitempty"`
	CallFrames  []CallFrame `json:"callFrames"`
	Parent      *StackTrace `json:"parent,omitempty"`
}

type RemoteObject struct {
	Type        string `json:"type"`
	Subtype     string `json:"subtype,omitempty"`
	ClassName   string `json:"className,omitempty"`
	Value       any    `json:"value,omitempty"`
	Description string `json:"description,omitempty"`
}

type ConsoleAPICalled struct {
	Type       string         `json:"type"`
	Args       []RemoteObject `json:"args"`
	Timestamp  float64        `json:"timestamp"` // ms since epoch
	StackTrace *StackTrace    `json:"stackTrace,omitempty"`
}

type ExceptionDetails struct {
	Text         string        `json:"text"`
	LineNumber   int           `json:"lineNumber"`
	ColumnNumber int           `json:"columnNumber"`
	URL          string        `json:"url,omitempty"`
	StackTrace   *StackTrace   `json:"stackTrace,omitempty"`
	Exception    *RemoteObject `json:"exception,omitempty"`
}

type ExceptionThrown struct {
	Timestamp        float64          `json:"timestamp"` // ms since epoch
	ExceptionDetails ExceptionDetails `json:"exceptionDetails"`
}

// ---- Log ----

type LogEntry struct {
	Source           string      `json:"source"`
	Level            string      `json:"level"`
	Text             string      `json:"text"`
	Timestamp        float64     `json:"timestamp"` // ms since epoch
	URL              string      `json:"url,omitempty"`
	LineNumber       int         `json:"lineNumber,omitempty"`
	StackTrace       *StackTrace `json:"stackTrace,omitempty"`
	NetworkRequestID string      `json:"networkRequestId,omitempty"`
}

type LogEntryAdded struct {
	Entry LogEntry `json:"entry"`
}

// ---- Page ----

type Frame struct {
	ID       string `json:"id"`
	ParentID string `json:"parentId,omitempty"`
	URL      string `json:"url"`
}

type FrameNavigated struct {
	Frame Frame  `json:"frame"`
	Type  string `json:"type,omitempty"`
}

// ---- Network ----

type NetRequest struct {
	URL             string         `json:"url"`
	URLFragment     string         `json:"urlFragment,omitempty"`
	Method          string         `json:"method"`
	Headers         map[string]any `json:"headers"`
	PostData        string         `json:"postData,omitempty"`
	HasPostData     bool           `json:"hasPostData,omitempty"`
	PostDataEntries []struct {
		Bytes string `json:"bytes,omitempty"`
	} `json:"postDataEntries,omitempty"`
}

type NetInitiator struct {
	Type       string      `json:"type"`
	Stack      *StackTrace `json:"stack,omitempty"`
	URL        string      `json:"url,omitempty"`
	LineNumber *float64    `json:"lineNumber,omitempty"`
	RequestID  string      `json:"requestId,omitempty"`
}

type ResourceTiming struct {
	RequestTime       float64 `json:"requestTime"` // seconds, monotonic baseline
	DNSStart          float64 `json:"dnsStart"`
	DNSEnd            float64 `json:"dnsEnd"`
	ConnectStart      float64 `json:"connectStart"`
	ConnectEnd        float64 `json:"connectEnd"`
	SSLStart          float64 `json:"sslStart"`
	SSLEnd            float64 `json:"sslEnd"`
	SendStart         float64 `json:"sendStart"`
	SendEnd           float64 `json:"sendEnd"`
	ReceiveHeadersEnd float64 `json:"receiveHeadersEnd"`
}

type NetResponse struct {
	URL               string          `json:"url"`
	Status            int             `json:"status"`
	StatusText        string          `json:"statusText"`
	Headers           map[string]any  `json:"headers"`
	MimeType          string          `json:"mimeType"`
	FromDiskCache     bool            `json:"fromDiskCache,omitempty"`
	FromServiceWorker bool            `json:"fromServiceWorker,omitempty"`
	FromPrefetchCache bool            `json:"fromPrefetchCache,omitempty"`
	EncodedDataLength float64         `json:"encodedDataLength"`
	Timing            *ResourceTiming `json:"timing,omitempty"`
	Protocol          string          `json:"protocol,omitempty"`
	RemoteIPAddress   string          `json:"remoteIPAddress,omitempty"`
	RemotePort        int             `json:"remotePort,omitempty"`
}

type RequestWillBeSent struct {
	RequestID        string       `json:"requestId"`
	LoaderID         string       `json:"loaderId"`
	DocumentURL      string       `json:"documentURL"`
	Request          NetRequest   `json:"request"`
	Timestamp        float64      `json:"timestamp"` // seconds, monotonic
	WallTime         float64      `json:"wallTime"`  // seconds since epoch
	Initiator        NetInitiator `json:"initiator"`
	RedirectResponse *NetResponse `json:"redirectResponse,omitempty"`
	Type             string       `json:"type,omitempty"`
	FrameID          string       `json:"frameId,omitempty"`
}

type RequestWillBeSentExtraInfo struct {
	RequestID string         `json:"requestId"`
	Headers   map[string]any `json:"headers"`
}

type ResponseReceived struct {
	RequestID string      `json:"requestId"`
	Timestamp float64     `json:"timestamp"`
	Type      string      `json:"type"`
	Response  NetResponse `json:"response"`
}

type ResponseReceivedExtraInfo struct {
	RequestID  string         `json:"requestId"`
	Headers    map[string]any `json:"headers"`
	StatusCode int            `json:"statusCode"`
}

type LoadingFinished struct {
	RequestID         string  `json:"requestId"`
	Timestamp         float64 `json:"timestamp"`
	EncodedDataLength float64 `json:"encodedDataLength"`
}

type CORSErrorStatus struct {
	CorsError       string `json:"corsError"`
	FailedParameter string `json:"failedParameter"`
}

type LoadingFailed struct {
	RequestID       string           `json:"requestId"`
	Timestamp       float64          `json:"timestamp"`
	Type            string           `json:"type"`
	ErrorText       string           `json:"errorText"`
	Canceled        bool             `json:"canceled,omitempty"`
	BlockedReason   string           `json:"blockedReason,omitempty"`
	CorsErrorStatus *CORSErrorStatus `json:"corsErrorStatus,omitempty"`
}

type RequestServedFromCache struct {
	RequestID string `json:"requestId"`
}

type GetResponseBodyResult struct {
	Body          string `json:"body"`
	Base64Encoded bool   `json:"base64Encoded"`
}

type GetRequestPostDataResult struct {
	PostData      string `json:"postData"`
	Base64Encoded bool   `json:"base64Encoded"`
}

// ---- WebSocket (Network domain) ----

type WebSocketCreated struct {
	RequestID string        `json:"requestId"`
	URL       string        `json:"url"`
	Initiator *NetInitiator `json:"initiator,omitempty"`
}

type WebSocketWillSendHandshakeRequest struct {
	RequestID string  `json:"requestId"`
	Timestamp float64 `json:"timestamp"`
	WallTime  float64 `json:"wallTime"`
	Request   struct {
		Headers map[string]any `json:"headers"`
	} `json:"request"`
}

type WebSocketHandshakeResponseReceived struct {
	RequestID string  `json:"requestId"`
	Timestamp float64 `json:"timestamp"`
	Response  struct {
		Status         int            `json:"status"`
		StatusText     string         `json:"statusText"`
		Headers        map[string]any `json:"headers"`
		RequestHeaders map[string]any `json:"requestHeaders,omitempty"`
	} `json:"response"`
}

type WebSocketFrame struct {
	RequestID string  `json:"requestId"`
	Timestamp float64 `json:"timestamp"`
	Response  struct {
		Opcode      float64 `json:"opcode"`
		Mask        bool    `json:"mask"`
		PayloadData string  `json:"payloadData"`
	} `json:"response"`
}

type WebSocketFrameError struct {
	RequestID    string  `json:"requestId"`
	Timestamp    float64 `json:"timestamp"`
	ErrorMessage string  `json:"errorMessage"`
}

type WebSocketClosed struct {
	RequestID string  `json:"requestId"`
	Timestamp float64 `json:"timestamp"`
}
