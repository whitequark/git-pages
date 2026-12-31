package git_pages

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"codeberg.org/git-pages/git-pages/src/archive"
	"codeberg.org/git-pages/git-pages/src/logc"
	"codeberg.org/git-pages/git-pages/src/model"
	"codeberg.org/git-pages/git-pages/src/names"
	exponential "github.com/jpillora/backoff"
	"github.com/kankanreno/go-snowflake"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	timestamppb "google.golang.org/protobuf/types/known/timestamppb"
)

var (
	auditNotifyOkCount = promauto.NewCounter(prometheus.CounterOpts{
		Name: "git_pages_audit_notify_ok",
		Help: "Count of successful audit notifications",
	})
	auditNotifyErrorCount = promauto.NewCounter(prometheus.CounterOpts{
		Name: "git_pages_audit_notify_error",
		Help: "Count of failed audit notifications",
	})
)

type principalKey struct{}

var PrincipalKey = principalKey{}

func WithPrincipal(ctx context.Context) context.Context {
	principal := &Principal{}
	return context.WithValue(ctx, PrincipalKey, principal)
}

func GetPrincipal(ctx context.Context) *Principal {
	if principal, ok := ctx.Value(PrincipalKey).(*Principal); ok {
		return principal
	}
	return nil
}

func DescribePrincipal(principal *Principal) string {
	var items []string
	if principal != nil {
		if principal.GetIpAddress() != "" {
			items = append(items, principal.GetIpAddress())
		}
		if principal.GetForgeUser() != nil {
			items = append(items, fmt.Sprintf("%s/%s(%d)",
				principal.GetForgeUser().GetOrigin(),
				principal.GetForgeUser().GetName(),
				principal.GetForgeUser().GetId()))
		}
		if principal.GetRepoUrl() != "" {
			items = append(items, principal.GetRepoUrl())
		}
		if principal.GetCliAdmin() {
			items = append(items, "<cli-admin>")
		}
	}
	if len(items) > 0 {
		return strings.Join(items, ",")
	} else {
		return "<unknown>"
	}
}

type reasonKey struct{}

var ReasonKey = reasonKey{}

func WithReason(ctx context.Context) context.Context {
	reason := new(string)
	return context.WithValue(ctx, ReasonKey, reason)
}

func GetReason(ctx context.Context) *string {
	if reason, ok := ctx.Value(ReasonKey).(*string); ok {
		return reason
	}
	return nil
}

var AuditSnowflakeStartTime = time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC)

type AuditID uint64

func GenerateAuditID() AuditID {
	inner, err := snowflake.NextID()
	if err != nil {
		panic(err)
	}
	return AuditID(inner)
}

func ParseAuditID(repr string) (AuditID, error) {
	inner, err := strconv.ParseInt(repr, 16, 64)
	if err != nil {
		return AuditID(0), err
	}
	return AuditID(inner), nil
}

func (id AuditID) IsValid() bool {
	return id != 0
}

func (id AuditID) String() string {
	return fmt.Sprintf("%016x", int64(id))
}

func (id AuditID) CompareTime(when time.Time) int {
	idMillis := int64(id) >> (snowflake.MachineIDLength + snowflake.SequenceLength)
	idMillis += AuditSnowflakeStartTime.UnixMilli()
	whenMillis := when.UTC().UnixNano() / 1e6
	return cmp.Compare(idMillis, whenMillis)
}

func EncodeAuditRecord(record *AuditRecord) (data []byte) {
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(record)
	if err != nil {
		panic(err)
	}
	return
}

func DecodeAuditRecord(data []byte) (record *AuditRecord, err error) {
	record = &AuditRecord{}
	err = proto.Unmarshal(data, record)
	return
}

func GetAuditID(record *AuditRecord) AuditID {
	return AuditID(record.GetId())
}

func DescribeAuditRecordResource(record *AuditRecord) string {
	desc := "<unknown>"
	if record.Domain != nil && record.Project != nil {
		desc = path.Join(*record.Domain, *record.Project)
	} else if record.Domain != nil {
		desc = *record.Domain
	}
	return desc
}

func IsAuditRecordDetachable(record *AuditRecord) bool {
	return record.GetEvent() == AuditEvent_CommitManifest
}

func IsAuditRecordDetached(record *AuditRecord) bool {
	return IsAuditRecordDetachable(record) && record.Manifest == nil
}

type AuditRecordScope int

const (
	AuditRecordComplete AuditRecordScope = iota
	AuditRecordNoManifest
)

func AuditRecordJSON(record *AuditRecord, scope AuditRecordScope) []byte {
	switch scope {
	case AuditRecordComplete:
		// as-is
	case AuditRecordNoManifest:
		// trim the manifest
		newRecord := &AuditRecord{}
		proto.Merge(newRecord, record)
		newRecord.Manifest = nil
		record = newRecord
	}

	json, err := protojson.MarshalOptions{
		Multiline:         true,
		EmitDefaultValues: true,
	}.Marshal(record)
	if err != nil {
		panic(err)
	}
	return json
}

// This function receives `id` and `record` separately because the record itself may have its
// ID missing or mismatched. While this is very unlikely, using the actual primary key as
// the filename is more robust.
func ExtractAuditRecord(ctx context.Context, id AuditID, record *AuditRecord, dest string) error {
	const mode = 0o400 // readable by current user, not writable

	err := os.WriteFile(filepath.Join(dest, fmt.Sprintf("%s-event.json", id)),
		AuditRecordJSON(record, AuditRecordNoManifest), mode)
	if err != nil {
		return err
	}

	if record.Manifest != nil {
		manifest := model.ManifestFromProto(record.Manifest)

		err = os.WriteFile(filepath.Join(dest, fmt.Sprintf("%s-manifest.json", id)),
			manifest.EncodeJSON(), mode)
		if err != nil {
			return err
		}

		tarball, err := os.OpenFile(filepath.Join(dest, fmt.Sprintf("%s-archive.tar", id)),
			os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		defer tarball.Close()

		err = archive.CollectTar(ctx, tarball, dataStorage, manifest, ManifestMetadata{})
		if err != nil {
			return err
		}
	}

	return nil
}

func AuditEventProcessor(command string, args []string) (http.Handler, error) {
	var err error

	// Resolve the command to an absolute path, as it will be run from a different current
	// directory, which would break e.g. `git-pages -audit-server tcp/:3004 ./handler.sh`.
	if command, err = exec.LookPath(command); err != nil {
		return nil, err
	}
	if command, err = filepath.Abs(command); err != nil {
		return nil, err
	}

	router := http.NewServeMux()
	router.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Go will cancel the request context if the client drops the connection. We don't want
		// that to interrupt processing. However, we also want the client (not the server) to
		// handle retries, so instead of spawning a goroutine to process the event, we do this
		// within the HTTP handler. If an error is returned, the notify goroutine in the worker
		// will retry the HTTP request (with backoff) until it succeeds.
		//
		// This is a somewhat idiosyncratic design and it's not clear that this is the best
		// possible approach (e.g. if the worker gets restarted and the event processing fails,
		// it will not be retried), but it should do the job for now. It is expected that
		// some form of observability is used to highlight event processor errors.
		ctx := context.WithoutCancel(r.Context())

		id, err := ParseAuditID(r.URL.RawQuery)
		if err != nil {
			logc.Warnf(ctx, "audit process err: malformed query\n")
			http.Error(w, "malformed query", http.StatusBadRequest)
			return
		} else {
			logc.Printf(ctx, "audit process %s", id)
		}

		record, err := backend.QueryAuditLog(ctx, id)
		if err != nil {
			logc.Warnf(ctx, "audit process err: missing record\n")
			http.Error(w, "missing record", http.StatusNotFound)
			return
		}

		args := append(args, id.String(), record.GetEvent().String())
		cmd := exec.CommandContext(ctx, command, args...)
		if cmd.Dir, err = os.MkdirTemp("", "auditRecord"); err != nil {
			panic(fmt.Errorf("mkdtemp: %w", err))
		}
		defer os.RemoveAll(cmd.Dir)

		if err = ExtractAuditRecord(ctx, id, record, cmd.Dir); err != nil {
			logc.Warnf(ctx, "audit process %s err: %s\n", id, err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		output, err := cmd.CombinedOutput()
		if err != nil {
			logc.Warnf(ctx, "audit process %s err: %s; %s\n", id, err, string(output))
			w.WriteHeader(http.StatusServiceUnavailable)
			if len(output) == 0 {
				fmt.Fprintln(w, err.Error())
			}
		} else {
			logc.Printf(ctx, "audit process %s ok: %s\n", id, string(output))
			w.WriteHeader(http.StatusOK)
		}
		w.Write(output)
	}))
	return router, nil
}

type auditedBackend struct {
	Backend
}

var _ Backend = (*auditedBackend)(nil)

func NewAuditedBackend(backend Backend) Backend {
	return &auditedBackend{backend}
}

// This function does not retry appending audit records; as such, if it returns an error,
// this error must interrupt whatever operation it was auditing. A corollary is that it is
// possible that appending an audit record succeeds but the audited operation fails.
// This is considered fine since the purpose of auditing is to record end user intent, not
// to be a 100% accurate reflection of performed actions. When in doubt, the audit records
// should be examined together with the application logs.
func (audited *auditedBackend) appendNewAuditRecord(
	ctx context.Context, record *AuditRecord,
) (id AuditID, err error) {
	if config.Audit.Collect {
		id = GenerateAuditID()
		record.Id = new(uint64(id))
		record.Timestamp = timestamppb.Now()
		record.Principal = GetPrincipal(ctx)
		if reason := GetReason(ctx); reason != nil && *reason != "" {
			record.Reason = GetReason(ctx)
		}

		err = audited.Backend.AppendAuditLog(ctx, id, record)
		if err != nil {
			err = fmt.Errorf("audit: %w", err)
		} else {
			var subject string
			if record.Project == nil {
				subject = *record.Domain
			} else {
				subject = path.Join(*record.Domain, *record.Project)
			}
			logc.Printf(ctx, "audit %s ok: %s %s\n", subject, id, record.Event.String())

			// Send a notification to the audit server, if configured, and try to make sure
			// it is delivered by retrying with exponential backoff on errors.
			notifyAudit(context.WithoutCancel(ctx), id)
		}
	}
	return
}

func notifyAudit(ctx context.Context, id AuditID) {
	if config.Audit.NotifyURL != nil {
		notifyURL := config.Audit.NotifyURL.URL
		notifyURL.RawQuery = id.String()

		client := http.Client{}
		if notifyURL.Scheme == "http+unix" {
			socketPath := fmt.Sprintf("/%s/%s", notifyURL.Host, notifyURL.Path)
			client.Transport = &http.Transport{
				DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
					var dialer net.Dialer
					return dialer.DialContext(ctx, "unix", socketPath)
				},
			}
			notifyURL.Scheme = "http"
			notifyURL.Host = "localhost"
			notifyURL.Path = ""
		}

		// See also the explanation in `AuditEventProcessor` above.
		go func() {
			backoff := exponential.Backoff{
				Jitter: true,
				Min:    time.Second * 1,
				Max:    time.Second * 60,
			}
			for {
				resp, err := client.Get(notifyURL.String())
				var body []byte
				if err == nil {
					body, _ = io.ReadAll(resp.Body)
					resp.Body.Close()
				}
				if err == nil && resp.StatusCode == http.StatusOK {
					logc.Printf(ctx, "audit notify %s ok: %s\n", id, string(body))
					auditNotifyOkCount.Inc()
					break
				} else {
					sleepFor := backoff.Duration()
					if err != nil {
						logc.Warnf(ctx, "audit notify %s err: %s (retry in %s)",
							id, err, sleepFor)
					} else {
						logc.Warnf(ctx, "audit notify %s fail: %s (retry in %s); %s",
							id, resp.Status, sleepFor, string(body))
					}
					auditNotifyErrorCount.Inc()
					time.Sleep(sleepFor)
				}
			}
		}()
	}
}

func (audited *auditedBackend) CommitManifest(
	ctx context.Context, site names.Site, manifest *Manifest, opts ModifyManifestOptions,
) error {
	id, err := audited.appendNewAuditRecord(ctx, &AuditRecord{
		Event:    AuditEvent_CommitManifest.Enum(),
		Domain:   new(site.Domain.String()),
		Project:  new(site.Project.String()),
		Manifest: manifest,
	})
	if err != nil {
		return err
	}

	err = audited.Backend.CommitManifest(ctx, site, manifest, opts)
	if err != nil && id.IsValid() {
		// We don't know if there is an error (e.g. if the domain is frozen) until we try actually
		// committing the manifest, meaning the audit record is always appended. But we also don't
		// need to keep the content pushed to frozen domains (i.e. spam or worse), and the detached
		// status provides some visual indication in the audit log.
		audited.Backend.DetachAuditRecord(ctx, id)
	}
	return err
}

func (audited *auditedBackend) DeleteManifest(
	ctx context.Context, site names.Site, opts ModifyManifestOptions,
) error {
	if _, err := audited.appendNewAuditRecord(ctx, &AuditRecord{
		Event:   AuditEvent_DeleteManifest.Enum(),
		Domain:  new(site.Domain.String()),
		Project: new(site.Project.String()),
	}); err != nil {
		return err
	}

	return audited.Backend.DeleteManifest(ctx, site, opts)
}

func (audited *auditedBackend) ExpireManifest(ctx context.Context, site names.Site) error {
	if _, err := audited.appendNewAuditRecord(ctx, &AuditRecord{
		Event:   AuditEvent_ExpireManifest.Enum(),
		Domain:  new(site.Domain.String()),
		Project: new(site.Project.String()),
	}); err != nil {
		return err
	}

	return audited.Backend.ExpireManifest(ctx, site)
}

func (audited *auditedBackend) FreezeDomain(ctx context.Context, domain names.Domain) error {
	if _, err := audited.appendNewAuditRecord(ctx, &AuditRecord{
		Event:  AuditEvent_FreezeDomain.Enum(),
		Domain: new(domain.String()),
	}); err != nil {
		return err
	}

	return audited.Backend.FreezeDomain(ctx, domain)
}

func (audited *auditedBackend) UnfreezeDomain(ctx context.Context, domain names.Domain) error {
	if _, err := audited.appendNewAuditRecord(ctx, &AuditRecord{
		Event:  AuditEvent_UnfreezeDomain.Enum(),
		Domain: new(domain.String()),
	}); err != nil {
		return err
	}

	return audited.Backend.UnfreezeDomain(ctx, domain)
}
