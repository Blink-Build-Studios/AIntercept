// schemareport reads the observer's unrecognized-shape samples from the object
// store and prints a redacted report of every endpoint/body shape we did NOT yet
// fully recognize — so coverage can be extended without anyone handing over
// sensitive data. It is a read-only companion to the observer and reuses the same
// OBSERVER_S3_* environment for bucket access.
//
// Typical hand-off use: a collaborator running the stack in their own account
// runs this and sends back the JSON. It contains structure only (keys + value
// TYPES, never values), and with --redact-keys even object keys are bucketed.
// The printed watermark_ns can be passed as --since on the next run so a re-run
// returns only new shapes.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/schemareport"
)

func main() {
	var (
		since      = flag.String("since", "", "only include samples newer than this (RFC3339 timestamp, or an integer unix-nanoseconds watermark from a previous run). Empty = all.")
		redactKeys = flag.Bool("redact-keys", false, "also scrub object KEYS in skeletons to length buckets (belt-and-suspenders; values are always scrubbed regardless)")
		format     = flag.String("format", "json", "output format: json | text")
		prefix     = flag.String("prefix", "", "object key prefix for schema samples (default: <OBSERVER_S3_PREFIX>/schema-samples, else schema-samples)")
		out        = flag.String("out", "", "write the report to this file instead of stdout")
	)
	flag.Parse()

	sinceNS, err := parseSince(*since)
	if err != nil {
		fmt.Fprintf(os.Stderr, "schemareport: invalid --since %q: %v\n", *since, err)
		os.Exit(2)
	}

	bucket := os.Getenv("OBSERVER_S3_BUCKET")
	if bucket == "" {
		fmt.Fprintln(os.Stderr, "schemareport: OBSERVER_S3_BUCKET is required")
		os.Exit(2)
	}
	samplePrefix := *prefix
	if samplePrefix == "" {
		base := strings.Trim(os.Getenv("OBSERVER_S3_PREFIX"), "/")
		samplePrefix = "schema-samples"
		if base != "" {
			samplePrefix = base + "/schema-samples"
		}
	}

	client, err := newS3Client(context.Background())
	if err != nil {
		fmt.Fprintf(os.Stderr, "schemareport: s3 client: %v\n", err)
		os.Exit(1)
	}

	agg := schemareport.NewAggregator(*redactKeys, sinceNS)
	objects, scanErr := schemareport.Scan(context.Background(), client, schemareport.ScanConfig{
		Bucket:  bucket,
		Prefix:  samplePrefix,
		SinceNS: sinceNS,
	}, agg)
	report := agg.Finish()
	report.ObjectsScanned = objects

	// Honest partial-data reporting: if the scan failed partway, still emit what we
	// gathered and say so loudly on stderr with a non-zero exit, rather than
	// pretending the report is complete.
	if scanErr != nil {
		fmt.Fprintf(os.Stderr, "schemareport: WARNING scan incomplete after %d objects: %v\n", objects, scanErr)
	}

	if err := writeReport(report, *format, *out); err != nil {
		fmt.Fprintf(os.Stderr, "schemareport: write report: %v\n", err)
		os.Exit(1)
	}

	// Always surface the watermark on stderr so it's easy to copy for --since next
	// run even when the report itself goes to a file.
	fmt.Fprintf(os.Stderr, "schemareport: scanned %d objects, %d samples, %d distinct endpoint shapes. "+
		"Next run: --since %d\n", report.ObjectsScanned, report.SamplesScanned, len(report.Endpoints), report.WatermarkNS)

	if scanErr != nil {
		os.Exit(1)
	}
}

// parseSince accepts an RFC3339 timestamp or a raw integer unix-nanoseconds
// watermark (what a previous run prints). Empty returns 0 (scan all).
func parseSince(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	if ns, err := strconv.ParseInt(s, 10, 64); err == nil {
		return ns, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return 0, fmt.Errorf("want RFC3339 or integer nanoseconds")
	}
	return t.UnixNano(), nil
}

// newS3Client builds an S3 client from the same OBSERVER_S3_* env the observer
// uses: endpoint + static keys for DigitalOcean Spaces/MinIO, or the default
// credential chain (IRSA) on AWS when keys are unset.
func newS3Client(ctx context.Context) (*s3.Client, error) {
	region := os.Getenv("OBSERVER_S3_REGION")
	loadOpts := []func(*config.LoadOptions) error{}
	if region != "" {
		loadOpts = append(loadOpts, config.WithRegion(region))
	}
	ak := os.Getenv("OBSERVER_S3_ACCESS_KEY_ID")
	sk := os.Getenv("OBSERVER_S3_SECRET_ACCESS_KEY")
	if ak != "" && sk != "" {
		loadOpts = append(loadOpts, config.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(ak, sk, ""),
		))
	}
	awsCfg, err := config.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, err
	}
	return s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		if ep := os.Getenv("OBSERVER_S3_ENDPOINT"); ep != "" {
			o.BaseEndpoint = aws.String(ep)
		}
		if os.Getenv("OBSERVER_S3_FORCE_PATH_STYLE") == "true" {
			o.UsePathStyle = true
		}
	}), nil
}

func writeReport(r schemareport.Report, format, outPath string) error {
	var data []byte
	var err error
	switch format {
	case "json":
		data, err = json.MarshalIndent(r, "", "  ")
		if err != nil {
			return err
		}
		data = append(data, '\n')
	case "text":
		data = []byte(renderText(r))
	default:
		return fmt.Errorf("unknown format %q (want json|text)", format)
	}
	if outPath == "" {
		_, err = os.Stdout.Write(data)
		return err
	}
	return os.WriteFile(outPath, data, 0o644)
}

// sectionTitle says what each of the report's lists is.
var sectionTitle = map[string]string{
	events.SampleUnrecognized:        "not in the endpoint catalog, or a parsed endpoint with a gap. Triage these",
	events.SampleIgnoredShapeChanged: "an ignored endpoint at a shape nobody reviewed. Review, then add the shape or move it to backlog",
	events.SampleBacklog:             "known endpoints not parsed yet, busiest first. Parse these",
	events.SampleClientEvent:         "client events the registry lacks. Run the registry merge",
}

// renderText is a compact human summary for a quick eyeball; JSON is the
// authoritative deliverable.
func renderText(r schemareport.Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Schema sample report  (generated %s)\n", r.GeneratedAt.Format(time.RFC3339))
	fmt.Fprintf(&b, "  objects=%d  samples=%d  endpoints=%d  keys_redacted=%v\n",
		r.ObjectsScanned, r.SamplesScanned, len(r.Endpoints), r.KeysRedacted)
	if r.SinceNS > 0 {
		fmt.Fprintf(&b, "  since=%d\n", r.SinceNS)
	}
	fmt.Fprintf(&b, "  by list: %v\n", r.ByStatus)
	fmt.Fprintf(&b, "  next run: --since %d\n\n", r.WatermarkNS)
	section := ""
	for i, ep := range r.Endpoints {
		if ep.Status != section {
			section = ep.Status
			fmt.Fprintf(&b, "== %s: %s\n\n", section, sectionTitle[section])
		}
		fmt.Fprintf(&b, "[%d] %s %s%s  (×%d, reason=%s)\n", i+1, ep.Method, ep.Host, ep.Path, ep.Count, ep.Reason)
		if ep.CatalogID != "" {
			fmt.Fprintf(&b, "     catalog: %s (%s)  %s\n", ep.CatalogID, ep.Channel, ep.Note)
		}
		if len(ep.Shapes) > 0 {
			fmt.Fprintf(&b, "     shapes: %s\n", strings.Join(ep.Shapes, " "))
		}
		if len(ep.Models) > 0 {
			fmt.Fprintf(&b, "     models: %s\n", strings.Join(ep.Models, ", "))
		}
		fmt.Fprintf(&b, "     statuses: %v\n", ep.Statuses)
		for _, s := range ep.RequestShapes {
			fmt.Fprintf(&b, "     request  [%s ×%d]: %s\n", variantKind(s), s.Count, variantBody(s))
		}
		for _, s := range ep.ResponseShapes {
			fmt.Fprintf(&b, "     response [%s ×%d]: %s\n", variantKind(s), s.Count, variantBody(s))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// variantKind is a shape's kind, and its framing when it has one.
func variantKind(s schemareport.ShapeVariant) string {
	if s.Framing != "" {
		return s.Kind + "/" + s.Framing
	}
	return s.Kind
}

// variantBody is a shape's skeleton, or a stream's skeletons by type.
func variantBody(s schemareport.ShapeVariant) string {
	switch {
	case s.Events != nil:
		b, _ := json.Marshal(map[string]any{"events": s.Events})
		return string(b)
	case s.Messages != nil:
		b, _ := json.Marshal(map[string]any{"messages": s.Messages})
		return string(b)
	}
	return string(s.Skeleton)
}
