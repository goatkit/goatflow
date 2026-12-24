package plugin

import (
	"context"
	"strings"
	"testing"
)

func TestSandboxRenderMarkdownToPdfRequiresPermission(t *testing.T) {
	inner := &mockInnerHostAPI{}
	s := NewSandboxedHostAPI(inner, "coach", ResourcePolicy{Status: "approved", Permissions: []Permission{
		{Type: "db", Access: "read"},
	}})
	if _, err := s.RenderMarkdownToPdf(context.Background(), "# Hi", PdfRenderOptions{}); err == nil {
		t.Fatal("RenderMarkdownToPdf without pdf permission: allowed, want denied")
	}
	if inner.pdfCalls != 0 {
		t.Errorf("inner renderer called %d times, want 0", inner.pdfCalls)
	}
}

func TestSandboxRenderMarkdownToPdfOversizedMarkdown(t *testing.T) {
	inner := &mockInnerHostAPI{}
	s := NewSandboxedHostAPI(inner, "coach", ResourcePolicy{Status: "approved", Permissions: []Permission{
		{Type: "pdf", Access: "write"},
	}})
	if _, err := s.RenderMarkdownToPdf(context.Background(), strings.Repeat("a", maxPdfMarkdownBytes+1), PdfRenderOptions{}); err == nil {
		t.Fatal("oversized markdown: allowed, want error")
	}
	if inner.pdfCalls != 0 {
		t.Errorf("inner renderer called %d times, want 0", inner.pdfCalls)
	}
	if _, err := s.RenderMarkdownToPdf(context.Background(), "# Hi", PdfRenderOptions{}); err != nil {
		t.Errorf("permitted render: %v", err)
	}
	if inner.pdfCalls != 1 {
		t.Errorf("inner renderer called %d times, want 1", inner.pdfCalls)
	}
}
