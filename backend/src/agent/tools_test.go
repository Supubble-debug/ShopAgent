package agent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func TestProductIDSetFromTextExtractsLiteralIDs(t *testing.T) {
	got := productIDSetFromText("把 p_dummyjson_016 和 p_mouse_001 加购")
	for _, id := range []string{"p_dummyjson_016", "p_mouse_001"} {
		if !got[id] {
			t.Fatalf("productIDSetFromText missing %s in %v", id, got)
		}
	}
}

func TestToolAddCartItemRejectsUnallowedProductID(t *testing.T) {
	runtime := &Runtime{}
	raw, _ := json.Marshal(map[string]any{
		"product_id": "p_mouse_001",
		"sku_id":     "sku_mouse_001",
		"quantity":   1,
	})

	observation := runtime.toolAddCartItem(context.Background(), "acct_001", raw, map[string]bool{})
	if observation.OK {
		t.Fatalf("toolAddCartItem OK = true, want false")
	}
	if observation.Message == "" {
		t.Fatalf("toolAddCartItem message is empty")
	}
}

func TestFirstImageAttachmentSupportsFileIDAliases(t *testing.T) {
	cases := []struct {
		name string
		in   domain.Attachment
		want string
	}{
		{name: "file_id", in: domain.Attachment{FileID: "file_new", Type: "image"}, want: "file_new"},
		{name: "attachment_id", in: domain.Attachment{AttachmentID: "file_old", Type: "image"}, want: "file_old"},
		{name: "file_url", in: domain.Attachment{URL: "/api/v1/files/file_url", Type: "image"}, want: "file_url"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := firstImageAttachment([]domain.Attachment{tc.in})
			if source == nil {
				t.Fatalf("firstImageAttachment returned nil")
			}
			if source.FileID != tc.want {
				t.Fatalf("FileID = %q, want %q", source.FileID, tc.want)
			}
		})
	}
}

func TestNormalizeImageToolSourceExtractsFileIDFromAPIURL(t *testing.T) {
	cases := []struct {
		name     string
		imageURL string
		want     string
	}{
		{name: "relative", imageURL: "/api/v1/files/file_abc123", want: "file_abc123"},
		{name: "absolute", imageURL: "http://127.0.0.1:8080/api/v1/files/file_def456?download=1", want: "file_def456"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fileID := ""
			objectKey := ""
			imageURL := tc.imageURL
			normalizeImageToolSource(&fileID, &objectKey, &imageURL)
			if fileID != tc.want {
				t.Fatalf("fileID = %q, want %q", fileID, tc.want)
			}
			if imageURL != "" {
				t.Fatalf("imageURL = %q, want empty after file_id extraction", imageURL)
			}
		})
	}
}
