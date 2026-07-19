package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"time"
)

// StatusReportVersion is the schema version of the provisioning status reports
// (docs/notes/provisioning-contract.md). Bump it only alongside that doc.
const StatusReportVersion = 1

// Provisioning status phases. A run emits exactly one "start", zero or more
// "step", and then exactly one terminal "success" or "failure".
const (
	phaseStart   = "start"
	phaseStep    = "step"
	phaseSuccess = "success"
	phaseFailure = "failure"
)

// StatusReport is the body POSTed to prospect.report for each provisioning
// milestone. Field naming mirrors the inspection manifest's conventions; the
// e2e stub records the sequence and the future server-side action engine
// implements the receiver (docs/notes/provisioning-contract.md).
type StatusReport struct {
	SchemaVersion int    `json:"schema_version"`
	SystemUUID    string `json:"system_uuid"`
	Phase         string `json:"phase"`          // start|step|success|failure
	Step          string `json:"step,omitempty"` // set for phase=step
	Message       string `json:"message,omitempty"`
	Error         string `json:"error,omitempty"` // set for phase=failure
	TargetDisk    string `json:"target_disk,omitempty"`
	ImageSHA256   string `json:"image_sha256,omitempty"`  // verified digest, once known
	BytesWritten  int64  `json:"bytes_written,omitempty"` // decompressed bytes written
	Timestamp     string `json:"timestamp"`               // RFC3339
}

// reporter POSTs provisioning status to the report URL, carrying context
// (system UUID, target disk, digest, bytes) that accumulates as the run
// progresses and is echoed on every subsequent report. Reports are best-effort:
// a down report server must never abort provisioning, so failures are logged,
// not fatal — except that we still *attempt* the terminal report.
type reporter struct {
	url    string
	token  string
	client *http.Client
	logf   func(string, ...any)

	// Progressive context included in every report once set.
	systemUUID   string
	targetDisk   string
	imageSHA256  string
	bytesWritten int64
}

func newReporter(url, token, systemUUID string, logf func(string, ...any)) *reporter {
	return &reporter{
		url:        url,
		token:      token,
		client:     &http.Client{Timeout: 10 * time.Second},
		logf:       logf,
		systemUUID: systemUUID,
	}
}

// post sends one status report. step is empty for start/success/failure;
// errStr is set only for failure. Best-effort with a couple of quick retries.
func (r *reporter) post(phase, step, message, errStr string) {
	if r.url == "" {
		r.logf("report: no prospect.report configured; %s/%s not sent (%s)", phase, step, message)
		return
	}
	rep := StatusReport{
		SchemaVersion: StatusReportVersion,
		SystemUUID:    r.systemUUID,
		Phase:         phase,
		Step:          step,
		Message:       message,
		Error:         errStr,
		TargetDisk:    r.targetDisk,
		ImageSHA256:   r.imageSHA256,
		BytesWritten:  r.bytesWritten,
		Timestamp:     time.Now().UTC().Format(time.RFC3339),
	}
	body, err := json.Marshal(rep)
	if err != nil {
		r.logf("report: marshal %s/%s: %v", phase, step, err)
		return
	}

	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		code, perr := r.postOnce(body)
		if perr == nil && code >= 200 && code < 300 {
			r.logf("report: %s%s accepted (%d)", phase, stepSuffix(step), code)
			return
		}
		if perr != nil {
			lastErr = perr
		} else {
			lastErr = &httpStatusError{code: code}
		}
		time.Sleep(time.Duration(attempt) * 500 * time.Millisecond)
	}
	r.logf("report: %s%s NOT delivered after retries: %v", phase, stepSuffix(step), lastErr)
}

func (r *reporter) postOnce(body []byte) (int, error) {
	req, err := http.NewRequest(http.MethodPost, r.url, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if r.token != "" {
		req.Header.Set("X-Prospect-Token", r.token)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode, nil
}

type httpStatusError struct{ code int }

func (e *httpStatusError) Error() string { return http.StatusText(e.code) }

func stepSuffix(step string) string {
	if step == "" {
		return ""
	}
	return "/" + step
}
