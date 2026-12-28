//go:build !js

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
)

// The model behind the agent of video.sh: a stand-in for the Anthropic API,
// reached through the daemon's proxy (KOTO_UPSTREAM). Asked for SHOWVIDEO it
// has the real agent in the guest make the clip with its Bash tool and then
// answer with the clip's path. Anything else gets "ok".

const (
	toolID  = "toolu_koto_e2e"
	makeCmd = "mkdir -p e2e && /opt/koto/bin/videodriver mkclip -frames /opt/koto/bin/frames.bin -out e2e/clip.webm && ls -l e2e"
	answer  = "Here is the recording:\n\n![the recording](e2e/clip.webm)\n\nIt is one minute long."
)

func serveModel(addr string) error {
	http.HandleFunc("/v1/messages/count_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"input_tokens":100}`)
	})
	http.HandleFunc("/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		var q struct {
			Model  string
			Stream bool
			Tools  []struct{ Name string }
		}
		_ = json.Unmarshal(b, &q)
		bash := false
		for _, t := range q.Tools {
			bash = bash || t.Name == "Bash"
		}
		text, tool := "ok", false
		switch s := string(b); {
		case !bash || !strings.Contains(s, "SHOWVIDEO"):
		case strings.Contains(s, toolID):
			text = answer
		default:
			tool = true
		}
		log.Printf("model: %d bytes, stream %v, %d tools -> tool call %v, %q", len(b), q.Stream, len(q.Tools), tool, text)
		answerModel(w, q.Model, q.Stream, text, tool)
	})
	return http.ListenAndServe(addr, nil)
}

type obj = map[string]any

func answerModel(w http.ResponseWriter, model string, stream bool, text string, tool bool) {
	block, stop := obj{"type": "text", "text": text}, "end_turn"
	if tool {
		block, stop = obj{"type": "tool_use", "id": toolID, "name": "Bash", "input": obj{"command": makeCmd, "description": "Make the clip"}}, "tool_use"
	}
	msg := obj{"id": "msg_koto_e2e", "type": "message", "role": "assistant", "model": model, "content": []any{block},
		"stop_reason": stop, "stop_sequence": nil, "usage": obj{"input_tokens": 100, "output_tokens": 20}}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(msg)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(event string, v obj) {
		v["type"] = event
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
	}
	start, delta := obj{"type": "text", "text": ""}, obj{"type": "text_delta", "text": text}
	if tool {
		in, _ := json.Marshal(block["input"])
		start, delta = obj{"type": "tool_use", "id": toolID, "name": "Bash", "input": obj{}}, obj{"type": "input_json_delta", "partial_json": string(in)}
	}
	msg["content"], msg["stop_reason"] = []any{}, nil
	send("message_start", obj{"message": msg})
	send("content_block_start", obj{"index": 0, "content_block": start})
	send("content_block_delta", obj{"index": 0, "delta": delta})
	send("content_block_stop", obj{"index": 0})
	send("message_delta", obj{"delta": obj{"stop_reason": stop, "stop_sequence": nil}, "usage": obj{"output_tokens": 20}})
	send("message_stop", obj{})
}
