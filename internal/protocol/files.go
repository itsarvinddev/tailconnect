package protocol

import (
	"errors"
	"fmt"
	"strings"
)

// FileTransferKind represents a control message in the file transfer lifecycle.
type FileTransferKind string

const (
	FileTransferOffer    FileTransferKind = "offer"
	FileTransferAccept   FileTransferKind = "accept"
	FileTransferReject   FileTransferKind = "reject"
	FileTransferProgress FileTransferKind = "progress"
	FileTransferComplete FileTransferKind = "complete"
	FileTransferCancel   FileTransferKind = "cancel"
)

// FileTransferEvent negotiates and reports resumable file transfers over the files DataChannel.
type FileTransferEvent struct {
	Kind             FileTransferKind `json:"kind"`
	TransferID       string           `json:"transfer_id"`
	FileName         string           `json:"file_name,omitempty"`
	SizeBytes        int64            `json:"size_bytes,omitempty"`
	MIMEType         string           `json:"mime_type,omitempty"`
	SHA256           string           `json:"sha256,omitempty"`
	BytesTransferred int64            `json:"bytes_transferred,omitempty"`
	Reason           string           `json:"reason,omitempty"`
}

// Validate checks fields required by each FileTransferKind.
func (e FileTransferEvent) Validate() error {
	if strings.TrimSpace(e.TransferID) == "" {
		return errors.New("transfer_id is required")
	}
	switch e.Kind {
	case FileTransferOffer:
		if strings.TrimSpace(e.FileName) == "" {
			return errors.New("file_name is required for offer")
		}
		if e.SizeBytes < 0 {
			return errors.New("size_bytes must be non-negative")
		}
	case FileTransferAccept, FileTransferReject, FileTransferProgress, FileTransferComplete, FileTransferCancel:
	default:
		return fmt.Errorf("unsupported file transfer kind %q", e.Kind)
	}
	if e.BytesTransferred < 0 {
		return errors.New("bytes_transferred must be non-negative")
	}
	return nil
}
