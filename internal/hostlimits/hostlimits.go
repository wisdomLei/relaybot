// Package hostlimits is the single source of the numeric limits the host
// enforces on plugin packages, script invocations, storage, outbound HTTP and
// saved settings. The values are exported by `relaybot limits --json` so the
// plugin SDK can machine-diff its author-facing table against this build
// instead of hand-copying numbers.
//
// Every constant here is part of the v1 public contract (package limits also
// carry ABI details, such as the queue depth, that the SDK marks internal);
// changing one requires a contract change order, and the test in this package
// locks the exported id set and values.
package hostlimits

// Package limits, enforced by internal/pluginpkg at preview and install.
const (
	PackageMaxBytes         = 256 << 20
	PackageFileMaxBytes     = 64 << 20
	PackageTotalMaxBytes    = 512 << 20
	PackageMaxEntries       = 4096
	PackageManifestMaxBytes = 256 << 10
)

// Script invocation limits, enforced by internal/scriptplugin.
const (
	InvocationTimeoutMsDefault     = 10000
	InvocationTimeoutMsMin         = 100
	InvocationTimeoutMsMax         = 30000
	InvocationResponseBytesDefault = 1 << 20
	InvocationResponseBytesMax     = 8 << 20
	InvocationQueueDepthDefault    = 16
	InvocationQueueDepthMax        = 64
)

// Private key-value storage limits.
const (
	StorageQuotaBytes  = 256 << 10
	StorageKeyMaxBytes = 128
)

// Outbound HTTP limits for ctx.http.fetch.
const (
	HTTPTimeoutMsDefault    = 10000
	HTTPTimeoutMsMin        = 100
	HTTPTimeoutMsMax        = 60000
	HTTPMaxRedirects        = 5
	HTTPHeaderValueMaxBytes = 8192
)

// HostDeliveryTTLMs is the host-side deadline for one plugin invocation or
// tool call. Every script timeout is shorter, so a script normally reports its
// own timeout first.
const HostDeliveryTTLMs = 120000

// Settings document limits, enforced by the panel on save.
const (
	SettingsMaxBytes      = 256 << 10
	SettingsMaxDepth      = 8
	SettingsMaxArrayItems = 100
)

// Entry is one exported limit. The JSON shape mirrors the SDK's limits.json
// entries so the two can be diffed field by field.
type Entry struct {
	ID        string `json:"id"`
	Value     int    `json:"value"`
	Unit      string `json:"unit"`
	Origin    string `json:"origin"`
	Stability string `json:"stability"`
	Source    string `json:"source"`
	AppliesTo string `json:"appliesTo"`
}

// Entries returns every limit whose value comes from a host Go constant, in a
// stable order. Entries the contract owns elsewhere (such as
// invocation.memoryMb.enforced, which is accepted but has no effect in v1) are
// not part of this list.
func Entries() []Entry {
	return []Entry{
		{"package.maxBytes", PackageMaxBytes, "bytes", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: PackageMaxBytes", "plugin zip size at preview and install"},
		{"package.maxFileBytes", PackageFileMaxBytes, "bytes", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: PackageFileMaxBytes", "one uncompressed zip entry"},
		{"package.maxTotalBytes", PackageTotalMaxBytes, "bytes", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: PackageTotalMaxBytes", "total uncompressed size of the zip"},
		{"package.maxEntries", PackageMaxEntries, "entries", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: PackageMaxEntries", "number of files in the zip"},
		{"package.maxPluginJsonBytes", PackageManifestMaxBytes, "bytes", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: PackageManifestMaxBytes", "plugin.json inside the zip"},
		{"invocation.timeoutMs.default", InvocationTimeoutMsDefault, "milliseconds", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: InvocationTimeoutMsDefault", "limits.timeoutMs when omitted"},
		{"invocation.timeoutMs.min", InvocationTimeoutMsMin, "milliseconds", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: InvocationTimeoutMsMin", "values below this are clamped up"},
		{"invocation.timeoutMs.max", InvocationTimeoutMsMax, "milliseconds", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: InvocationTimeoutMsMax", "packages above this are rejected at install"},
		{"invocation.maxResponseBytes.default", InvocationResponseBytesDefault, "bytes", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: InvocationResponseBytesDefault", "return values, tool results and HTTP bodies"},
		{"invocation.maxResponseBytes.max", InvocationResponseBytesMax, "bytes", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: InvocationResponseBytesMax", "runtime clamp; install does not reject larger values"},
		{"invocation.queueDepth.default", InvocationQueueDepthDefault, "invocations", "host", "internal",
			"github.com/wisdomLei/relaybot/internal/hostlimits: InvocationQueueDepthDefault", "per-plugin serial queue"},
		{"invocation.queueDepth.max", InvocationQueueDepthMax, "invocations", "host", "internal",
			"github.com/wisdomLei/relaybot/internal/hostlimits: InvocationQueueDepthMax", "per-plugin serial queue"},
		{"storage.quotaBytes", StorageQuotaBytes, "bytes", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: StorageQuotaBytes", "whole storage.json after JSON encoding; fixed in v1"},
		{"storage.keyMaxBytes", StorageKeyMaxBytes, "bytes", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: StorageKeyMaxBytes", "ctx.storage keys, 1..128 bytes"},
		{"http.timeoutMs.default", HTTPTimeoutMsDefault, "milliseconds", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: HTTPTimeoutMsDefault", "ctx.http.fetch timeoutMs when omitted"},
		{"http.timeoutMs.min", HTTPTimeoutMsMin, "milliseconds", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: HTTPTimeoutMsMin", "ctx.http.fetch timeoutMs clamp"},
		{"http.timeoutMs.max", HTTPTimeoutMsMax, "milliseconds", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: HTTPTimeoutMsMax", "ctx.http.fetch timeoutMs clamp"},
		{"http.maxRedirects", HTTPMaxRedirects, "redirects", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: HTTPMaxRedirects", "every redirect is re-checked against the allowlist"},
		{"http.headerValueMaxBytes", HTTPHeaderValueMaxBytes, "bytes", "host", "internal",
			"github.com/wisdomLei/relaybot/internal/hostlimits: HTTPHeaderValueMaxBytes", "longer request header values are dropped silently"},
		{"host.deliveryTtlMs", HostDeliveryTTLMs, "milliseconds", "host", "internal",
			"github.com/wisdomLei/relaybot/internal/hostlimits: HostDeliveryTTLMs", "host-side delivery deadline; every script timeout is shorter"},
		{"settings.maxBytes", SettingsMaxBytes, "bytes", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: SettingsMaxBytes", "saved settings document, checked by the panel"},
		{"settings.maxDepth", SettingsMaxDepth, "levels", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: SettingsMaxDepth", "saved settings document"},
		{"settings.maxArrayItems", SettingsMaxArrayItems, "items", "host", "stable",
			"github.com/wisdomLei/relaybot/internal/hostlimits: SettingsMaxArrayItems", "each array in a saved settings document"},
	}
}
