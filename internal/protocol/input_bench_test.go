package protocol

import (
	"encoding/json"
	"testing"
)

func BenchmarkInputDecode(b *testing.B) {
	event := InputEvent{Kind: InputMouseMove, X: 0.42, Y: 0.58}
	compact, err := EncodeInputBinary(event)
	if err != nil {
		b.Fatal(err)
	}
	verbose, err := json.Marshal(event)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("Binary", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(compact)))
		for b.Loop() {
			ev, err := DecodeInputBinary(compact)
			if err != nil || ev.Kind != event.Kind {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(len(compact)), "wire_bytes")
	})
	b.Run("JSON", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(verbose)))
		for b.Loop() {
			var ev InputEvent
			if err := json.Unmarshal(verbose, &ev); err != nil || ev.Kind != event.Kind {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(len(verbose)), "wire_bytes")
	})
}
