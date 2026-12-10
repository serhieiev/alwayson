package ui

import (
	"alwayson-rebuild/internal/usage"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"google.golang.org/genai"
)

// The browser sends mono PCM16 at 16 kHz. Only the server connects to Gemini.
func (o Options) voice(w http.ResponseWriter, r *http.Request) {
	if o.Client == nil {
		http.Error(w, "Start the controller with --gemini to use voice.", 503)
		return
	}
	var upgrade websocket.Upgrader // Default same-origin check.
	ws, err := upgrade.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	ws.SetReadLimit(64 << 10)
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()
	live, err := o.Client.ConnectLive(ctx, &genai.LiveConnectConfig{
		SystemInstruction: &genai.Content{Parts: []*genai.Part{{Text: o.Prompt + " Answer briefly for a listener."}}},
		Tools:             o.readTools(), ResponseModalities: []genai.Modality{genai.ModalityAudio},
		InputAudioTranscription: &genai.AudioTranscriptionConfig{}, OutputAudioTranscription: &genai.AudioTranscriptionConfig{},
	})
	if err != nil {
		msg := "Gemini Live could not open the selected voice model."
		var capped *usage.CapError
		if errors.As(err, &capped) {
			msg = capped.Error()
		}
		_ = ws.WriteJSON(event{Type: "error", Text: msg})
		return
	}
	closeBoth := func() { ws.Close(); live.Close() }
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()
	defer closeBoth()
	if err = ws.WriteJSON(event{Type: "ready", Text: o.VoiceModel}); err != nil {
		return
	}

	// The budget timer and Live reader share the single browser socket writer.
	var browserWriter sync.Mutex
	sendBrowser := func(kind int, data []byte) error {
		browserWriter.Lock()
		defer browserWriter.Unlock()
		ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return ws.WriteMessage(kind, data)
	}
	sendEvent := func(e event) error {
		data, err := json.Marshal(e)
		if err != nil {
			return err
		}
		return sendBrowser(websocket.TextMessage, data)
	}
	timerDone := make(chan struct{})
	go func() {
		defer close(timerDone)
		last := time.Now()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		defer func() { o.Client.Tracker.VoiceTime(o.VoiceModel, time.Since(last), false) }()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				err := o.Client.Tracker.VoiceTime(o.VoiceModel, now.Sub(last), true)
				last = now
				if err != nil {
					_ = sendEvent(event{Type: "error", Text: err.Error()})
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-timerDone }()
	// Audio from the browser and tool replies share one upstream WebSocket writer.
	var writeLive sync.Mutex
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		for {
			msg, err := live.Receive()
			if err != nil {
				if ctx.Err() == nil {
					_ = sendEvent(event{Type: "error", Text: "Gemini Live disconnected."})
				}
				return
			}
			if u := msg.UsageMetadata; u != nil {
				o.Client.Tracker.Tokens(o.VoiceModel, int64(u.PromptTokenCount), int64(u.ResponseTokenCount)+int64(u.ThoughtsTokenCount), int64(u.TotalTokenCount))
			}
			if msg.ServerContent != nil {
				sc := msg.ServerContent
				if sc.Interrupted {
					if sendEvent(event{Type: "interrupted"}) != nil {
						return
					}
				}
				if sc.InputTranscription != nil && sc.InputTranscription.Text != "" {
					if sendEvent(event{Type: "transcript", Role: "user", Text: sc.InputTranscription.Text}) != nil {
						return
					}
				}
				if sc.OutputTranscription != nil && sc.OutputTranscription.Text != "" {
					if sendEvent(event{Type: "transcript", Role: "model", Text: sc.OutputTranscription.Text}) != nil {
						return
					}
				}
				if sc.ModelTurn != nil {
					for _, p := range sc.ModelTurn.Parts {
						if p != nil && p.InlineData != nil && strings.HasPrefix(p.InlineData.MIMEType, "audio/pcm") {
							if sendBrowser(websocket.BinaryMessage, p.InlineData.Data) != nil {
								return
							}
						}
					}
				}
				if sc.TurnComplete {
					if sendEvent(event{Type: "turn_complete"}) != nil {
						return
					}
				}
			}
			if msg.ToolCall != nil {
				var replies []*genai.FunctionResponse
				for _, fc := range msg.ToolCall.FunctionCalls {
					if fc == nil {
						continue
					}
					if sendEvent(event{Type: "tool", Name: fc.Name}) != nil {
						return
					}
					replies = append(replies, o.call(ctx, fc))
				}
				writeLive.Lock()
				err = live.SendToolResponse(genai.LiveToolResponseInput{FunctionResponses: replies})
				writeLive.Unlock()
				if err != nil {
					return
				}
			}
			if msg.GoAway != nil {
				_ = sendEvent(event{Type: "error", Text: "Live session ended. Start voice again to reconnect."})
				return
			}
		}
	}()
	for ctx.Err() == nil {
		kind, data, err := ws.ReadMessage()
		if err != nil {
			break
		}
		var input genai.LiveRealtimeInput
		switch kind {
		case websocket.BinaryMessage:
			if len(data) == 0 || len(data)%2 != 0 {
				continue
			}
			input.Audio = &genai.Blob{MIMEType: "audio/pcm;rate=16000", Data: data}
		case websocket.TextMessage:
			var msg event
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			switch msg.Type {
			case "end":
				input.AudioStreamEnd = true
			case "text":
				input.Text = msg.Text
			default:
				continue
			}
		default:
			continue
		}
		writeLive.Lock()
		err = live.SendRealtimeInput(input)
		writeLive.Unlock()
		if err != nil {
			break
		}
	}
	cancel()
	<-done
}
