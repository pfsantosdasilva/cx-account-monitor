// Package config loads service configuration from the environment.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/rules"
)

const minTokenLen = 16

// The bounds of INCIDENT_COOLDOWN. The maximum is how long a resolved incident
// is kept (incidents.TTL).
const (
	defaultCooldown = 30 * time.Minute
	minCooldown     = time.Minute
	maxCooldown     = 24 * time.Hour
)

// The bounds of SIM_DAILY_CAP: it is a cost guard, so it cannot be set high.
const (
	defaultSimDailyCap = 3000
	maxSimDailyCap     = 10000
)

// The bounds of ANALYTICS_DAILY_CAP, a cost guard too.
const (
	defaultAnalyticsDailyCap = 500
	maxAnalyticsDailyCap     = 5000
)

var (
	regionRe    = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)
	tableNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{3,255}$`)
	queueNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)
	busNameRe   = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,256}$`)
	// S3 naming: 3-63 lowercase letters, digits, dots and hyphens, starting and
	// ending with a letter or digit.
	bucketNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
)

// Config holds the runtime settings of the service.
type Config struct {
	HTTPAddr         string
	Region           string
	DynamoDBEndpoint string // empty means the real AWS endpoint
	SQSEndpoint      string // empty means the real AWS endpoint
	TableName        string
	// TelemetryQueueURL, when set, is used as is; otherwise the URL is looked
	// up from TelemetryQueueName.
	TelemetryQueueName string
	TelemetryQueueURL  string
	// ArchiveBucket, when set, receives the raw event archive; otherwise it is
	// written under ArchiveDir (local runs).
	ArchiveBucket string
	ArchiveDir    string
	S3Endpoint    string // empty means the real AWS endpoint
	// IngestToken authenticates POST /v1/events. It is a secret: never log it.
	// Only LoadAPI sets it, so no other binary holds it.
	IngestToken string
	// AnalyticsDailyCap is the most analytics queries run on one UTC day. Only
	// LoadAPI sets it.
	AnalyticsDailyCap int
}

// LoadAPI is Load plus the settings only the HTTP API needs: it requires
// INGEST_TOKEN, and reads ANALYTICS_DAILY_CAP.
func LoadAPI(getenv func(string) string) (Config, error) {
	c, err := Load(getenv)
	c.IngestToken = strings.TrimSpace(getenv("INGEST_TOKEN"))
	if len(c.IngestToken) < minTokenLen {
		// The value is a secret, so it is not part of the message.
		err = errors.Join(err, fmt.Errorf("INGEST_TOKEN is required, at least %d characters", minTokenLen))
	}
	c.AnalyticsDailyCap = defaultAnalyticsDailyCap
	if v := strings.TrimSpace(getenv("ANALYTICS_DAILY_CAP")); v != "" {
		n, parseErr := strconv.Atoi(v)
		if parseErr != nil || n < 1 || n > maxAnalyticsDailyCap {
			err = errors.Join(err, fmt.Errorf("ANALYTICS_DAILY_CAP %q must be a number from 1 to %d", v, maxAnalyticsDailyCap))
		}
		c.AnalyticsDailyCap = n
	}
	return c, err
}

// Evaluator holds the settings of the evaluator.
type Evaluator struct {
	Config
	Rules    []rules.Rule
	Cooldown time.Duration // how long a resolved incident is not opened again
	// EventBusName, when set, receives the events; otherwise they go to the
	// queue BusOutQueueName (local runs).
	EventBusName    string
	BusOutQueueName string
}

// LoadEvaluator is Load plus the settings only the evaluator needs: ALERT_RULES
// (a JSON document; empty means the built-in rules), INCIDENT_COOLDOWN,
// EVENT_BUS_NAME and BUS_OUT_QUEUE_NAME.
func LoadEvaluator(getenv func(string) string) (Evaluator, error) {
	base, err := Load(getenv)
	c := Evaluator{Config: base, Cooldown: defaultCooldown}
	errs := []error{err}

	c.EventBusName = strings.TrimSpace(getenv("EVENT_BUS_NAME"))
	if c.EventBusName != "" && !busNameRe.MatchString(c.EventBusName) {
		errs = append(errs, fmt.Errorf("EVENT_BUS_NAME %q is invalid", c.EventBusName))
	}
	c.BusOutQueueName = strings.TrimSpace(getenv("BUS_OUT_QUEUE_NAME"))
	if c.BusOutQueueName == "" {
		c.BusOutQueueName = "cx-account-monitor-bus-out"
	}
	if !queueNameRe.MatchString(c.BusOutQueueName) {
		errs = append(errs, fmt.Errorf("BUS_OUT_QUEUE_NAME %q is invalid", c.BusOutQueueName))
	}

	if doc := strings.TrimSpace(getenv("ALERT_RULES")); doc != "" {
		c.Rules, err = rules.Parse([]byte(doc))
	} else {
		c.Rules, err = rules.Default()
	}
	if err != nil {
		errs = append(errs, fmt.Errorf("ALERT_RULES: %w", err))
	}
	if v := strings.TrimSpace(getenv("INCIDENT_COOLDOWN")); v != "" {
		c.Cooldown, err = time.ParseDuration(v)
		if err != nil || c.Cooldown < minCooldown || c.Cooldown > maxCooldown {
			errs = append(errs, fmt.Errorf("INCIDENT_COOLDOWN %q must be a duration from %s to %s", v, minCooldown, maxCooldown))
		}
	}
	return c, errors.Join(errs...)
}

// Simulator holds the settings of the scheduled simulator.
type Simulator struct {
	Config
	DailyCap int // most events sent on one UTC day
}

// LoadSimulator is Load plus SIM_DAILY_CAP.
func LoadSimulator(getenv func(string) string) (Simulator, error) {
	base, err := Load(getenv)
	c := Simulator{Config: base, DailyCap: defaultSimDailyCap}
	if v := strings.TrimSpace(getenv("SIM_DAILY_CAP")); v != "" {
		n, parseErr := strconv.Atoi(v)
		if parseErr != nil || n < 1 || n > maxSimDailyCap {
			err = errors.Join(err, fmt.Errorf("SIM_DAILY_CAP %q must be a number from 1 to %d", v, maxSimDailyCap))
		}
		c.DailyCap = n
	}
	return c, err
}

// Load reads the settings shared by every binary using getenv (usually
// os.Getenv), applies defaults and validates the result.
func Load(getenv func(string) string) (Config, error) {
	get := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}
	c := Config{
		HTTPAddr:           get("HTTP_ADDR", ":8080"),
		Region:             get("AWS_REGION", "us-east-1"),
		DynamoDBEndpoint:   get("DYNAMODB_ENDPOINT", ""),
		SQSEndpoint:        get("SQS_ENDPOINT", ""),
		TableName:          get("TABLE_NAME", "cx-account-monitor"),
		TelemetryQueueName: get("TELEMETRY_QUEUE_NAME", "cx-account-monitor-telemetry"),
		TelemetryQueueURL:  get("TELEMETRY_QUEUE_URL", ""),
		ArchiveBucket:      get("ARCHIVE_BUCKET", ""),
		ArchiveDir:         get("ARCHIVE_DIR", "./dist/archive"),
		S3Endpoint:         get("S3_ENDPOINT", ""),
	}
	return c, c.validate()
}

func (c Config) validate() error {
	var errs []error
	if _, port, err := net.SplitHostPort(c.HTTPAddr); err != nil || port == "" {
		errs = append(errs, fmt.Errorf("HTTP_ADDR %q must be host:port", c.HTTPAddr))
	}
	if !regionRe.MatchString(c.Region) {
		errs = append(errs, fmt.Errorf("AWS_REGION %q is not a valid region", c.Region))
	}
	for _, u := range []struct{ name, value string }{
		{"DYNAMODB_ENDPOINT", c.DynamoDBEndpoint},
		{"SQS_ENDPOINT", c.SQSEndpoint},
		{"TELEMETRY_QUEUE_URL", c.TelemetryQueueURL},
		{"S3_ENDPOINT", c.S3Endpoint},
	} {
		if u.value == "" {
			continue
		}
		p, err := url.Parse(u.value)
		if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
			errs = append(errs, fmt.Errorf("%s %q must be an http(s) URL", u.name, u.value))
		}
	}
	if !tableNameRe.MatchString(c.TableName) {
		errs = append(errs, fmt.Errorf("TABLE_NAME %q is invalid", c.TableName))
	}
	if !queueNameRe.MatchString(c.TelemetryQueueName) {
		errs = append(errs, fmt.Errorf("TELEMETRY_QUEUE_NAME %q is invalid", c.TelemetryQueueName))
	}
	if c.ArchiveBucket != "" && (!bucketNameRe.MatchString(c.ArchiveBucket) || strings.Contains(c.ArchiveBucket, "..")) {
		errs = append(errs, fmt.Errorf("ARCHIVE_BUCKET %q is not a valid bucket name", c.ArchiveBucket))
	}
	return errors.Join(errs...)
}
