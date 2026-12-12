package storage

import (
	"bytes"
	"context"
	"testing"
)

func TestMockProviderEdgeCasesAndVietnameseUnicode(t *testing.T) {
	ctx := context.Background()
	m := NewMockProvider()

	// 0-byte file & 1-byte file & Vietnamese Unicode filename
	m.PutFile("/Ảnh Đám Cưới/0byte.txt", []byte{})
	m.PutFile("/Ảnh Đám Cưới/1byte.bin", []byte{0x7f})
	m.PutFile("/Video CapCut/Cảnh quay đẹp 4K.mp4", []byte("abcdef"))

	items, err := m.List(ctx, "/Ảnh Đám Cưới")
	if err != nil || len(items) != 2 {
		t.Fatalf("List failed: items=%+v err=%v", items, err)
	}

	e0, err := m.Stat(ctx, "/Ảnh Đám Cưới/0byte.txt")
	if err != nil || e0.Size != 0 {
		t.Fatalf("Stat 0-byte failed: %+v err=%v", e0, err)
	}

	e1, err := m.Stat(ctx, "/Ảnh Đám Cưới/1byte.bin")
	if err != nil || e1.Size != 1 {
		t.Fatalf("Stat 1-byte failed: %+v err=%v", e1, err)
	}
	b1, err := m.ReadRangeExact(ctx, e1, 0, 10)
	if err != nil || !bytes.Equal(b1, []byte{0x7f}) {
		t.Fatalf("ReadRangeExact 1-byte failed: %x err=%v", b1, err)
	}

	// Rename Vietnamese filename
	if err := m.Rename(ctx, "/Video CapCut/Cảnh quay đẹp 4K.mp4", "/Video CapCut/Final_TiếngViệt.mp4"); err != nil {
		t.Fatalf("Rename failed: %v", err)
	}
	if _, err := m.Stat(ctx, "/Video CapCut/Final_TiếngViệt.mp4"); err != nil {
		t.Fatalf("Stat renamed file failed: %v", err)
	}
}
