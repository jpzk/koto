package ws

import (
	"context"
	"encoding/json"
	"io"
)

// Report posts one batch of telemetry (POST /telemetry, package telemetry):
// the status of the answer, and whether the daemon collects metrics.
func (s Site) Report(ctx context.Context, body []byte) (status int, metrics bool, err error) {
	resp, err := s.do(ctx, Request{Method: "POST", ContentType: "application/json", Body: body}, "/telemetry", s.Secrets.Load())
	if err != nil {
		return 0, false, err
	}
	defer resp.Body.Close()
	var ans struct {
		Metrics bool `json:"metrics"`
	}
	if resp.StatusCode == statusOK {
		_ = json.NewDecoder(io.LimitReader(resp.Body, maxAuthAnswer)).Decode(&ans)
	}
	return resp.StatusCode, ans.Metrics, nil
}
