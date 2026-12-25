// Package config reads Agora's settings from the environment.
package config

import (
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is every setting, documented in docs/configuration.md.
type Config struct {
	Port        string // PORT
	BaseURL     string // BASE_URL, e.g. https://agora.sstools.co
	DatabaseURL string // DATABASE_URL

	// Portiko sign-in.
	Issuer       string // PORTIKO_ISSUER
	ClientID     string // PORTIKO_CLIENT_ID
	ClientSecret string // PORTIKO_CLIENT_SECRET
	CookieKey    []byte // COOKIE_KEY, hex, at least 32 bytes
	SessionKey   []byte // SESSION_KEY, hex, exactly 32 bytes (pgstore sealing)
	// Embedded is the identity provider Agora runs itself (PORTIKO_EMBEDDED=1);
	// nil when PORTIKO_ISSUER names an external one. See portiko.go.
	Embedded *Embedded
	// Invites is who may join (SIGNUP, ADMIN_EMAILS, ...). See invites.go.
	Invites Invites

	// Storage.
	S3Region     string // S3_REGION (default us-east-1)
	S3Endpoint   string // S3_ENDPOINT, for S3-compatible servers (MinIO); empty for AWS
	S3AccessKey  string // S3_ACCESS_KEY, with S3_ENDPOINT
	S3SecretKey  string // S3_SECRET_KEY, with S3_ENDPOINT
	AWSProfile   string // AWS_PROFILE, optional; otherwise the default credential chain
	BucketPrefix string // BUCKET_PREFIX (default "agora-")
	StorageDir   string // STORAGE_DIR: use Poikile's filesystem store instead of S3
	LogBucket    string // S3_LOG_BUCKET, optional access-log bucket
	MaxFileBytes int64  // MAX_FILE_BYTES (default 10 MiB)
	DailyUpload  int64  // ROOM_DAILY_UPLOAD_BYTES (default 200 MiB per room per 24 hours; 0 turns it off)
	RoomBudget   int64  // ROOM_BUDGET_BYTES (default 10 GiB)
	// RoomDeleteAfter is how long a deleted room waits, hidden and
	// restorable by its owner, before it is removed (0032).
	RoomDeleteAfter time.Duration // ROOM_DELETE_AFTER_DAYS (default 14)
	// Room zip archives (0033): how long a ready archive is kept, and how
	// large one may be.
	RoomArchiveKeep     time.Duration // ROOM_ARCHIVE_HOURS (default 48)
	RoomArchiveMaxBytes int64         // ROOM_ARCHIVE_MAX_BYTES (default 4 GiB)
	// Artifacts (0075): the most files, and bytes in all, one version may
	// have.
	ArtifactMaxFiles int   // ARTIFACT_MAX_FILES (default 50)
	ArtifactMaxBytes int64 // ARTIFACT_MAX_BYTES (default 25 MiB)
	// ArtifactDeleteAfter is how long a deleted artifact waits, hidden and
	// restorable by its owner, before it is removed (0077).
	ArtifactDeleteAfter time.Duration // ARTIFACT_DELETE_AFTER_DAYS (default: ROOM_DELETE_AFTER_DAYS)

	// Development.
	Insecure bool // INSECURE=1 allows http:// and drops Secure cookies

	LogLevel string // LOG_LEVEL: debug, info, warn, error

	// Hosted agents (docs/remote-agents.md).
	RunQueueTTL       time.Duration // RUN_QUEUE_TTL: fail queued runs no runner could take after this long (default 15m; 0 keeps them)
	AllowSharedAgents bool          // ALLOW_SHARED_AGENTS: let owners share agents into other people's rooms (default false)
	DownloadsDir      string        // DOWNLOADS_DIR: where the kolo binaries served at /downloads/ live; empty serves none
	LullEvery         time.Duration // LULL_CHECK_EVERY: how often to look for teams whose rooms went quiet (default 1m; 0 turns lull checks off)

	// UpdateCheck asks the website once a day for a newer release (0204,
	// UPDATE_CHECK; on unless turned off, never with INSECURE=1).
	UpdateCheck bool

	// System 1 routing (docs/system1-routing.md). Off when System1URL is empty.
	System1URL           string        // SYSTEM1_URL: laya-server base URLs, comma-separated, fastest first; the rest are fallbacks
	System1Key           string        // SYSTEM1_KEY: bearer tokens, one for all servers or one per URL in the same order
	System1Timeout       time.Duration // SYSTEM1_TIMEOUT_MS (default 3000)
	System1InFlight      int           // SYSTEM1_INFLIGHT, requests at once (default 4)
	System1Burst         int           // SYSTEM1_BURST, routed runs per agent per conversation per minute (default 3)
	System1Threshold     float64       // SYSTEM1_THRESHOLD, least P(request) (0 = tuned default)
	System1FollowThresh  float64       // SYSTEM1_FOLLOW_THRESHOLD, least P(request) right after an agent spoke
	System1FitMin        float64       // SYSTEM1_FIT_MIN, least P(fit)
	System1Margin        float64       // SYSTEM1_MARGIN, how close to the best another responder must fit
	System1FanMin        float64       // SYSTEM1_FAN_MIN, least P(fit) for another responder to a message that asks several things
	System1GroupMin      float64       // SYSTEM1_GROUP_MIN, least P(one of them) for a message to a group by role
	System1MaxResponders int           // SYSTEM1_MAX_RESPONDERS, most agents one message wakes (default 8)
	System1FollowMargin  float64       // SYSTEM1_FOLLOW_MARGIN, how much better another agent must fit to take over from the last speaker

	// A run's context (docs/hosted-agents.md, docs/system1-routing.md).
	ContextWindow   int           // CONTEXT_WINDOW: messages System 1 reads to choose a run's context (default 100, at most 200)
	ContextRecent   int           // CONTEXT_RECENT: the plain window sent without selection or when it fails (default 40)
	ContextDays     int           // CONTEXT_DAYS: a run's context reads only messages newer than this many days (default 2; 0 is no age limit); a team may set its own
	System1Context  bool          // SYSTEM1_CONTEXT: on (default, when SYSTEM1_URL is set) or off
	System1CtxLimit time.Duration // SYSTEM1_CONTEXT_TIMEOUT_MS: how long a selection may take before the plain window is sent (default 10000)

	// Voice messages (0120): Earshot speech-to-text servers. Off when EarshotURL is empty.
	EarshotURL     string        // EARSHOT_URL: Earshot base URLs, comma-separated, fastest first; the rest are fallbacks
	EarshotKey     string        // EARSHOT_KEY: bearer tokens, one for all servers or one per URL in the same order
	EarshotTimeout time.Duration // EARSHOT_TIMEOUT_MS: how long one transcription may take, failover included (default 120000)
	// Reading messages aloud (0272): Mouthpiece text-to-speech servers. Off when MouthpieceURL is empty.
	MouthpieceURL string // MOUTHPIECE_URL: Mouthpiece base URLs, comma-separated, fastest first; the rest are fallbacks
	MouthpieceKey string // MOUTHPIECE_KEY: bearer tokens, one for all servers or one per URL in the same order

	// Web Push (docs/notifications.md#web-push). See push.go.
	Push Push

	// FeedReadTTL is how long a read entry stays in the notifications
	// feed (FEED_READ_TTL, default 10m; docs/notifications.md#feed).
	FeedReadTTL time.Duration

	// OpenRouterURL is OpenRouter's API, read (without a key) for model
	// details (OPENROUTER_URL, default https://openrouter.ai/api/v1; 0094).
	OpenRouterURL string
}

// Load reads and validates the environment.
func Load() (*Config, error) {
	c := &Config{
		Port:         env("PORT", "8090"),
		BaseURL:      strings.TrimSuffix(os.Getenv("BASE_URL"), "/"),
		DatabaseURL:  os.Getenv("DATABASE_URL"),
		Issuer:       os.Getenv("PORTIKO_ISSUER"),
		ClientID:     os.Getenv("PORTIKO_CLIENT_ID"),
		ClientSecret: os.Getenv("PORTIKO_CLIENT_SECRET"),
		S3Region:     env("S3_REGION", "us-east-1"),
		S3Endpoint:   os.Getenv("S3_ENDPOINT"),
		S3AccessKey:  os.Getenv("S3_ACCESS_KEY"),
		S3SecretKey:  os.Getenv("S3_SECRET_KEY"),
		AWSProfile:   os.Getenv("AWS_PROFILE"),
		BucketPrefix: env("BUCKET_PREFIX", "agora-"),
		StorageDir:   os.Getenv("STORAGE_DIR"),
		LogBucket:    os.Getenv("S3_LOG_BUCKET"),
		Insecure:     os.Getenv("INSECURE") == "1",
		LogLevel:     env("LOG_LEVEL", "info"),
		DownloadsDir: strings.TrimSpace(os.Getenv("DOWNLOADS_DIR")),
	}
	var errs []string
	need := func(name, v string) {
		if v == "" {
			errs = append(errs, name+" is required")
		}
	}
	need("BASE_URL", c.BaseURL)
	need("DATABASE_URL", c.DatabaseURL)
	if u, err := url.Parse(c.BaseURL); c.BaseURL != "" && (err != nil || u.Host == "" || u.Path != "" || (u.Scheme != "https" && !(c.Insecure && u.Scheme == "http"))) {
		errs = append(errs, "BASE_URL must be https://host (http only with INSECURE=1), with no path")
	}
	var err error
	if c.CookieKey, err = hexKey("COOKIE_KEY", 32, false); err != nil {
		errs = append(errs, err.Error())
	}
	if c.SessionKey, err = hexKey("SESSION_KEY", 32, true); err != nil {
		errs = append(errs, err.Error())
	}
	if c.S3Endpoint != "" && (c.S3AccessKey == "" || c.S3SecretKey == "") {
		errs = append(errs, "S3_ENDPOINT needs S3_ACCESS_KEY and S3_SECRET_KEY")
	}
	if c.MaxFileBytes, err = envInt("MAX_FILE_BYTES", 10<<20); err != nil {
		errs = append(errs, err.Error())
	}
	if c.RoomBudget, err = envInt("ROOM_BUDGET_BYTES", 10<<30); err != nil {
		errs = append(errs, err.Error())
	}
	if n, err := envInt("ARTIFACT_MAX_FILES", 50); err != nil || n > 1000 {
		errs = append(errs, "ARTIFACT_MAX_FILES must be a whole number from 1 to 1000")
	} else {
		c.ArtifactMaxFiles = int(n)
	}
	if c.ArtifactMaxBytes, err = envInt("ARTIFACT_MAX_BYTES", 25<<20); err != nil {
		errs = append(errs, err.Error())
	}
	if v := os.Getenv("ROOM_DAILY_UPLOAD_BYTES"); v == "0" {
		c.DailyUpload = 0
	} else if c.DailyUpload, err = envInt("ROOM_DAILY_UPLOAD_BYTES", 200<<20); err != nil {
		errs = append(errs, err.Error())
	}
	if n, err := envInt("ROOM_DELETE_AFTER_DAYS", 14); err != nil || n > 365 {
		errs = append(errs, "ROOM_DELETE_AFTER_DAYS must be a whole number of days from 1 to 365")
	} else {
		c.RoomDeleteAfter = time.Duration(n) * 24 * time.Hour
	}
	roomDays := int64(c.RoomDeleteAfter / (24 * time.Hour))
	if roomDays < 1 {
		roomDays = 14
	}
	if n, err := envInt("ARTIFACT_DELETE_AFTER_DAYS", roomDays); err != nil || n > 365 {
		errs = append(errs, "ARTIFACT_DELETE_AFTER_DAYS must be a whole number of days from 1 to 365")
	} else {
		c.ArtifactDeleteAfter = time.Duration(n) * 24 * time.Hour
	}
	if n, err := envInt("ROOM_ARCHIVE_HOURS", 48); err != nil || n > 24*30 {
		errs = append(errs, "ROOM_ARCHIVE_HOURS must be a whole number of hours from 1 to 720")
	} else {
		c.RoomArchiveKeep = time.Duration(n) * time.Hour
	}
	if c.RoomArchiveMaxBytes, err = envInt("ROOM_ARCHIVE_MAX_BYTES", 4<<30); err != nil {
		errs = append(errs, err.Error())
	}
	if c.RunQueueTTL, err = envMinutes("RUN_QUEUE_TTL", 15*time.Minute); err != nil {
		errs = append(errs, err.Error())
	}
	if c.LullEvery, err = envMinutes("LULL_CHECK_EVERY", time.Minute); err != nil {
		errs = append(errs, err.Error())
	}
	if strings.TrimSpace(os.Getenv("UPDATE_CHECK")) == "" {
		c.UpdateCheck = true
	} else if c.UpdateCheck, err = envBool("UPDATE_CHECK"); err != nil {
		errs = append(errs, err.Error())
	}
	c.UpdateCheck = c.UpdateCheck && !c.Insecure
	if c.AllowSharedAgents, err = envBool("ALLOW_SHARED_AGENTS"); err != nil {
		errs = append(errs, err.Error())
	}
	c.OpenRouterURL = strings.TrimSuffix(strings.TrimSpace(os.Getenv("OPENROUTER_URL")), "/")
	if c.OpenRouterURL != "" {
		if u, err := url.Parse(c.OpenRouterURL); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			errs = append(errs, "OPENROUTER_URL must be http(s)://host[:port][/path]")
		}
	}
	c.System1URL = strings.TrimSpace(os.Getenv("SYSTEM1_URL"))
	c.System1Key = os.Getenv("SYSTEM1_KEY")
	for _, s := range strings.Split(c.System1URL, ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		if u, err := url.Parse(s); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			errs = append(errs, "SYSTEM1_URL must be http(s)://host[:port][/path], comma-separated for fallbacks")
		}
	}
	if n, err := envInt("SYSTEM1_TIMEOUT_MS", 3000); err != nil {
		errs = append(errs, err.Error())
	} else {
		c.System1Timeout = time.Duration(n) * time.Millisecond
	}
	if n, err := envInt("SYSTEM1_INFLIGHT", 4); err != nil {
		errs = append(errs, err.Error())
	} else {
		c.System1InFlight = int(n)
	}
	if n, err := envInt("SYSTEM1_BURST", 3); err != nil {
		errs = append(errs, err.Error())
	} else {
		c.System1Burst = int(n)
	}
	if n, err := envInt("SYSTEM1_MAX_RESPONDERS", 8); err != nil {
		errs = append(errs, err.Error())
	} else {
		c.System1MaxResponders = int(n)
	}
	if n, err := envInt("CONTEXT_WINDOW", 100); err != nil || n > 200 {
		errs = append(errs, "CONTEXT_WINDOW must be a whole number from 1 to 200")
	} else {
		c.ContextWindow = int(n)
	}
	if n, err := envInt("CONTEXT_RECENT", 40); err != nil || n > 200 {
		errs = append(errs, "CONTEXT_RECENT must be a whole number from 1 to 200")
	} else {
		c.ContextRecent = int(n)
	}
	if n, err := envInt("CONTEXT_DAYS", 2); err != nil || n < 0 || n > 365 {
		errs = append(errs, "CONTEXT_DAYS must be a whole number from 0 (no age limit) to 365")
	} else {
		c.ContextDays = int(n)
	}
	c.EarshotURL = strings.TrimSpace(os.Getenv("EARSHOT_URL"))
	c.EarshotKey = os.Getenv("EARSHOT_KEY")
	for _, s := range strings.Split(c.EarshotURL, ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		if u, err := url.Parse(s); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			errs = append(errs, "EARSHOT_URL must be http(s)://host[:port][/path], comma-separated for fallbacks")
		}
	}
	c.MouthpieceURL = strings.TrimSpace(os.Getenv("MOUTHPIECE_URL"))
	c.MouthpieceKey = os.Getenv("MOUTHPIECE_KEY")
	for _, s := range strings.Split(c.MouthpieceURL, ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		if u, err := url.Parse(s); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			errs = append(errs, "MOUTHPIECE_URL must be http(s)://host[:port][/path], comma-separated for fallbacks")
		}
	}
	if n, err := envInt("EARSHOT_TIMEOUT_MS", 120000); err != nil || n < 1000 {
		errs = append(errs, "EARSHOT_TIMEOUT_MS must be a whole number of at least 1000")
	} else {
		c.EarshotTimeout = time.Duration(n) * time.Millisecond
	}
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv("SYSTEM1_CONTEXT"))); v {
	case "", "on", "1", "true", "yes":
		c.System1Context = true
	case "off", "0", "false", "no":
	default:
		errs = append(errs, "SYSTEM1_CONTEXT must be on or off")
	}
	if n, err := envInt("SYSTEM1_CONTEXT_TIMEOUT_MS", 10000); err != nil {
		errs = append(errs, err.Error())
	} else {
		c.System1CtxLimit = time.Duration(n) * time.Millisecond
	}
	for _, f := range []struct {
		name string
		dst  *float64
	}{{"SYSTEM1_THRESHOLD", &c.System1Threshold}, {"SYSTEM1_FOLLOW_THRESHOLD", &c.System1FollowThresh},
		{"SYSTEM1_FIT_MIN", &c.System1FitMin}, {"SYSTEM1_MARGIN", &c.System1Margin}, {"SYSTEM1_FOLLOW_MARGIN", &c.System1FollowMargin},
		{"SYSTEM1_FAN_MIN", &c.System1FanMin}, {"SYSTEM1_GROUP_MIN", &c.System1GroupMin}} {
		if v := os.Getenv(f.name); v != "" {
			x, err := strconv.ParseFloat(v, 64)
			if err != nil || x <= 0 || x > 1 {
				errs = append(errs, f.name+" must be a number in (0, 1]")
				continue
			}
			*f.dst = x
		}
	}
	errs = append(errs, loadPortiko(c)...)
	errs = append(errs, loadInvites(c)...)
	errs = append(errs, loadPush(c)...)
	if d, err := envMinutes("FEED_READ_TTL", 10*time.Minute); err != nil || d <= 0 {
		errs = append(errs, "FEED_READ_TTL must be a positive duration such as 10m")
	} else {
		c.FeedReadTTL = d
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("config:\n  %s", strings.Join(errs, "\n  "))
	}
	return c, nil
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int64) (int64, error) {
	v := os.Getenv(k)
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", k)
	}
	return n, nil
}

// envMinutes reads a duration: a Go duration ("15m", "90s") or a whole
// number of minutes. "0" turns the feature off.
func envMinutes(k string, def time.Duration) (time.Duration, error) {
	v := strings.TrimSpace(os.Getenv(k))
	if v == "" {
		return def, nil
	}
	if n, err := strconv.Atoi(v); err == nil && n >= 0 {
		return time.Duration(n) * time.Minute, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%s must be a duration such as 15m, or a number of minutes", k)
	}
	return d, nil
}

func envBool(k string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(k))) {
	case "", "0", "false", "no", "off":
		return false, nil
	case "1", "true", "yes", "on":
		return true, nil
	}
	return false, fmt.Errorf("%s must be true or false", k)
}

func hexKey(name string, n int, exact bool) ([]byte, error) {
	v := os.Getenv(name)
	if v == "" {
		return nil, fmt.Errorf("%s is required (generate with: openssl rand -hex 32)", name)
	}
	b, err := hex.DecodeString(v)
	if err != nil || len(b) < n || (exact && len(b) != n) {
		return nil, fmt.Errorf("%s must be %d bytes of hex (openssl rand -hex 32)", name, n)
	}
	return b, nil
}
