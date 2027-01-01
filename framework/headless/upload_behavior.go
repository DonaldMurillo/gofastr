package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// UploadBehaviorName is the module that validates chosen files, manages queues, syncs standalone triggers, and takes chosen files back.
const UploadBehaviorName = "headless-upload"

// UploadPreviewBehaviorName is the demand-loaded module that renders object-URL image previews (strip, avatar, cover, and custom card thumbnails) with automatic revocation.
const UploadPreviewBehaviorName = "headless-upload-preview"

// UploadTransferBehaviorName is the demand-loaded module that owns XHR progress UI, transfer controls, and form-submit XHR progress, delegating async file pipelines to headless-upload-chunked.
const UploadTransferBehaviorName = "headless-upload-transfer"

// UploadChunkedBehaviorName is the demand-loaded module that implements direct multipart, presigned PUT, and resumable Upload-Offset chunked upload pipelines for headless-upload-transfer.
const UploadChunkedBehaviorName = "headless-upload-chunked"

var (
	ensureUploadBehaviorOnce         sync.Once
	ensureUploadPreviewBehaviorOnce  sync.Once
	ensureUploadTransferBehaviorOnce sync.Once
	ensureUploadChunkedBehaviorOnce  sync.Once
)

func ensureUploadBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureUploadBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(UploadBehaviorName, behaviorsFS.MustString("upload.js"),
			uiregistry.Markers("[data-hui-drop]", "[data-hui-drop-trigger]"))
	})
}

func ensureUploadPreviewBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureUploadPreviewBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(UploadPreviewBehaviorName, behaviorsFS.MustString("upload_preview.js"),
			uiregistry.Markers("[data-hui-drop-preview-for]", "[data-hui-drop-item-template]"))
	})
}

func ensureUploadTransferBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureUploadTransferBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(UploadTransferBehaviorName, behaviorsFS.MustString("upload_transfer.js"),
			uiregistry.Markers("[data-hui-upload-mode]"))
	})
}

func ensureUploadChunkedBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureUploadChunkedBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(UploadChunkedBehaviorName, behaviorsFS.MustString("upload_chunked.js"),
			uiregistry.Markers("[data-hui-upload-url]"))
	})
}
