package git_pages

import "codeberg.org/git-pages/git-pages/src/schema"

type Type = schema.Type

type Transform = schema.Transform

type AuditEvent = schema.AuditEvent

type Entry = schema.Entry

type RedirectRule = schema.RedirectRule

type Header = schema.Header

type HeaderRule = schema.HeaderRule

type BasicCredential = schema.BasicCredential

type BasicAuthRule = schema.BasicAuthRule

type Problem = schema.Problem

type Manifest = schema.Manifest

type AuditRecord = schema.AuditRecord

type Principal = schema.Principal

type ForgeUser = schema.ForgeUser

const (
	Type_InvalidEntry = schema.Type_InvalidEntry

	Type_Directory = schema.Type_Directory

	Type_InlineFile = schema.Type_InlineFile

	Type_ExternalFile = schema.Type_ExternalFile

	Type_Symlink = schema.Type_Symlink
)

const (
	Transform_Identity = schema.Transform_Identity

	Transform_Zstd = schema.Transform_Zstd
)

const (
	AuditEvent_InvalidEvent = schema.AuditEvent_InvalidEvent

	AuditEvent_CommitManifest = schema.AuditEvent_CommitManifest

	AuditEvent_DeleteManifest = schema.AuditEvent_DeleteManifest

	AuditEvent_ExpireManifest = schema.AuditEvent_ExpireManifest

	AuditEvent_FreezeDomain = schema.AuditEvent_FreezeDomain

	AuditEvent_UnfreezeDomain = schema.AuditEvent_UnfreezeDomain

	AuditEvent_CorruptedEvent = schema.AuditEvent_CorruptedEvent
)
