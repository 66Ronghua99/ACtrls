package promptinput

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"

	"github.com/66Ronghua99/Hydra/internal/agent/files"
	"github.com/66Ronghua99/Hydra/internal/agent/runtime"
	"github.com/66Ronghua99/Hydra/internal/protocol"
)

const (
	MaxPromptImages         = 4
	MaxSingleImageBytes     = 2 << 20
	MaxTotalImageBytes      = 6 << 20
	MaxPromptFiles          = 10
	MaxSingleFileEmbedBytes = files.DefaultContextEmbedBytes
	MaxTotalFileEmbedBytes  = 256 << 10
)

// ContextFileResolver validates and prepares project files for prompt context injection.
type ContextFileResolver interface {
	ResolveContextFile(projectPath, relPath string, startLine, endLine int, maxEmbedBytes int) (*files.ContextFile, *protocol.RPCError)
}

var allowedImageMIMEs = map[string]bool{
	"image/png":  true,
	"image/jpeg": true,
	"image/webp": true,
	"image/gif":  true,
}

// Resolve validates text + mixed attachments (images and project_file references)
// and resolves them into a runtime.PromptInput ready for driver execution.
func Resolve(resolver ContextFileResolver, projectPath, text string, attachments []protocol.PromptAttachment) (runtime.PromptInput, *protocol.RPCError) {
	input := runtime.PromptInput{Text: text}
	if strings.TrimSpace(text) == "" && len(attachments) == 0 {
		return input, &protocol.RPCError{Code: protocol.ErrBadRequest, Message: "prompt text or attachments required"}
	}
	if len(attachments) == 0 {
		return input, nil
	}

	var imageAtts []protocol.PromptAttachment
	var fileAtts []protocol.PromptAttachment
	for _, att := range attachments {
		switch strings.ToLower(strings.TrimSpace(att.Type)) {
		case "image":
			imageAtts = append(imageAtts, att)
		case "project_file":
			fileAtts = append(fileAtts, att)
		default:
			return runtime.PromptInput{}, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: fmt.Sprintf("unsupported attachment type %q", att.Type),
			}
		}
	}

	if len(imageAtts) > 0 {
		imgs, rpcErr := ResolveImages(imageAtts)
		if rpcErr != nil {
			return runtime.PromptInput{}, rpcErr
		}
		input.Images = imgs
	}
	if len(fileAtts) > 0 {
		resolvedFiles, rpcErr := ResolveProjectFiles(resolver, projectPath, fileAtts)
		if rpcErr != nil {
			return runtime.PromptInput{}, rpcErr
		}
		input.Files = resolvedFiles
	}
	return input, nil
}

// ResolveImages validates image attachments (count, MIME allowlist, base64 integrity,
// byte limits, and magic-byte content type sniffing) and returns canonical ResolvedImages.
func ResolveImages(attachments []protocol.PromptAttachment) ([]runtime.ResolvedImage, *protocol.RPCError) {
	if len(attachments) == 0 {
		return nil, nil
	}
	var out []runtime.ResolvedImage
	imgCount := 0
	totalImgBytes := 0

	for _, att := range attachments {
		if strings.ToLower(strings.TrimSpace(att.Type)) != "image" {
			continue
		}
		imgCount++
		if imgCount > MaxPromptImages {
			return nil, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: fmt.Sprintf("too many image attachments (max %d)", MaxPromptImages),
			}
		}
		mime := strings.ToLower(strings.TrimSpace(att.MIMEType))
		if !allowedImageMIMEs[mime] {
			return nil, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: fmt.Sprintf("unsupported image mime_type %q", att.MIMEType),
			}
		}
		b64 := strings.TrimSpace(att.DataBase64)
		if b64 == "" {
			return nil, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: "image attachment data_base64 is required",
			}
		}
		if strings.ContainsAny(b64, "\r\n\t ") {
			return nil, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: "image attachment data_base64 must not contain whitespace or newlines",
			}
		}
		if base64.StdEncoding.DecodedLen(len(b64)) > MaxSingleImageBytes+2 {
			return nil, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: fmt.Sprintf("image attachment exceeds %d bytes limit", MaxSingleImageBytes),
			}
		}
		decoded, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(decoded) == 0 {
			return nil, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: "image attachment contains invalid base64 data",
			}
		}
		if len(decoded) > MaxSingleImageBytes {
			return nil, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: fmt.Sprintf("image attachment exceeds %d bytes limit", MaxSingleImageBytes),
			}
		}
		totalImgBytes += len(decoded)
		if totalImgBytes > MaxTotalImageBytes {
			return nil, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: fmt.Sprintf("total image attachments exceed %d bytes limit", MaxTotalImageBytes),
			}
		}
		detected := http.DetectContentType(decoded)
		if detected != mime {
			return nil, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: fmt.Sprintf("image content type mismatch: declared %q, detected %q", mime, detected),
			}
		}
		out = append(out, runtime.ResolvedImage{
			MIMEType:   mime,
			DataBase64: base64.StdEncoding.EncodeToString(decoded),
			Name:       strings.TrimSpace(att.Name),
			SizeBytes:  len(decoded),
		})
	}
	return out, nil
}

// ResolveProjectFiles validates and resolves project_file attachments via the read-only
// ContextFileResolver with per-file (64 KiB) and total (256 KiB) inline embed budgets.
func ResolveProjectFiles(resolver ContextFileResolver, projectPath string, attachments []protocol.PromptAttachment) ([]runtime.ResolvedFile, *protocol.RPCError) {
	if len(attachments) == 0 {
		return nil, nil
	}
	var out []runtime.ResolvedFile
	fileCount := 0
	remainingEmbed := MaxTotalFileEmbedBytes
	cleanRoot := strings.TrimSpace(projectPath)

	for _, att := range attachments {
		if strings.ToLower(strings.TrimSpace(att.Type)) != "project_file" {
			continue
		}
		fileCount++
		if fileCount > MaxPromptFiles {
			return nil, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: fmt.Sprintf("too many project file attachments (max %d)", MaxPromptFiles),
			}
		}
		if cleanRoot == "" {
			return nil, &protocol.RPCError{
				Code:    protocol.ErrBadRequest,
				Message: "project file attachments require a mounted workspace",
			}
		}
		if resolver == nil {
			return nil, &protocol.RPCError{
				Code:    protocol.ErrInternal,
				Message: "file context resolver not configured",
			}
		}
		budget := MaxSingleFileEmbedBytes
		if remainingEmbed < budget {
			budget = remainingEmbed
		}
		cf, rpcErr := resolver.ResolveContextFile(cleanRoot, att.Path, att.StartLine, att.EndLine, budget)
		if rpcErr != nil {
			return nil, rpcErr
		}
		if cf.Mode == "embedded" {
			remainingEmbed -= len(cf.Content)
			if remainingEmbed < 0 {
				remainingEmbed = 0
			}
		}
		out = append(out, runtime.ResolvedFile{
			RelPath:   cf.RelPath,
			AbsPath:   cf.AbsPath,
			URI:       cf.URI,
			MIMEType:  cf.MIMEType,
			StartLine: cf.StartLine,
			EndLine:   cf.EndLine,
			Mode:      cf.Mode,
			Content:   cf.Content,
			SizeBytes: cf.SizeBytes,
		})
	}
	return out, nil
}
