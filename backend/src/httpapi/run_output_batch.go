package httpapi

import "github.com/LYP-leo/xzxg-shop/backend/src/domain"

// The execution loop serializes access. Both text protocols share a bounded
// batch; cards, thoughts and other structural events flush in their exact order.
type runOutputBatch struct {
	events    []domain.SSEEvent
	textBytes int
}

func (b *runOutputBatch) append(e domain.SSEEvent) (flush bool) {
	if e.Type == "text_delta" && len(b.events) > 0 && b.events[len(b.events)-1].Type == "text_delta" {
		b.events[len(b.events)-1].Delta += e.Delta
	} else {
		b.events = append(b.events, e)
	}
	switch {
	case e.Type == "text_delta":
		b.textBytes += len(e.Delta)
	case e.Type == "content_delta" && e.Part != nil && e.Part.Type == "text":
		b.textBytes += len(e.Part.Content)
	default:
		return true
	}
	return b.textBytes >= 1024
}

func (b *runOutputBatch) clear() {
	b.events = nil
	b.textBytes = 0
}
