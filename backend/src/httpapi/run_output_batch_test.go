package httpapi

import (
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func TestRunOutputBatchKeepsBothTextProtocolsUntilCard(t *testing.T) {
	var batch runOutputBatch
	legacy := domain.SSEEvent{Type: "content_delta", Part: &domain.AgentBlock{Type: "text", Content: "正文"}}
	canonical := domain.SSEEvent{Type: "text_delta", Delta: "正文"}
	if batch.append(legacy) || batch.append(canonical) {
		t.Fatal("text events must not force a per-token database write")
	}
	if !batch.append(domain.SSEEvent{Type: "block_delta", Block: &domain.AgentBlock{Type: "product_card"}}) {
		t.Fatal("a card must flush preceding text immediately")
	}
	for i, kind := range []string{"content_delta", "text_delta", "block_delta"} {
		if batch.events[i].Type != kind {
			t.Fatalf("event order changed: %+v", batch.events)
		}
	}
}

func TestRunOutputBatchBoundsPayloadAndResetsAfterCommit(t *testing.T) {
	var batch runOutputBatch
	text := strings.Repeat("x", 512)
	if batch.append(domain.SSEEvent{Type: "content_delta", Part: &domain.AgentBlock{Type: "text", Content: text}}) {
		t.Fatal("flushed before the payload boundary")
	}
	if !batch.append(domain.SSEEvent{Type: "text_delta", Delta: text}) {
		t.Fatal("combined protocol payload exceeded the batch boundary")
	}
	batch.clear()
	if len(batch.events) != 0 || batch.append(domain.SSEEvent{Type: "text_delta", Delta: "next"}) {
		t.Fatal("a committed batch leaked events or size into the next batch")
	}
}

func TestRunOutputBatchCoalescesOnlyAdjacentCanonicalText(t *testing.T) {
	var batch runOutputBatch
	batch.append(domain.SSEEvent{Type: "text_delta", Delta: "a"})
	batch.append(domain.SSEEvent{Type: "text_delta", Delta: "b"})
	batch.append(domain.SSEEvent{Type: "thinking_delta"})
	batch.append(domain.SSEEvent{Type: "text_delta", Delta: "c"})
	if len(batch.events) != 3 || batch.events[0].Delta != "ab" || batch.events[1].Type != "thinking_delta" || batch.events[2].Delta != "c" {
		t.Fatalf("thought/text boundary lost: %+v", batch.events)
	}
}
