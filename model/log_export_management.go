package model

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/go-redis/redis/v8"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

var ErrLogExportListQuery = errors.New("invalid export list query")

type LogExportListQuery struct {
	Scope          string `form:"scope"`
	CreatorID      int    `form:"creator_id"`
	CreatorKeyword string `form:"creator_keyword"`
	CustomerID     int    `form:"customer_id"`
	Source         string `form:"source"`
	Mode           string `form:"mode"`
	Status         string `form:"status"`
	CreatedAfter   int64  `form:"created_after"`
	CreatedBefore  int64  `form:"created_before"`
	JobID          string `form:"job_id"`
	Limit          int    `form:"limit"`
	Cursor         string `form:"cursor"`
}

func (q *LogExportListQuery) Validate() error {
	q.CreatorKeyword = strings.TrimSpace(q.CreatorKeyword)
	if q.Limit == 0 {
		q.Limit = 20
	}
	if q.Limit < 1 || q.Limit > 100 || q.CreatorID < 0 || q.CustomerID < 0 ||
		utf8.RuneCountInString(q.CreatorKeyword) > 64 || len(q.Cursor) > 2048 ||
		q.CreatedAfter < 0 || q.CreatedBefore < 0 || q.CreatedAfter > 253402300799 || q.CreatedBefore > 253402300799 ||
		(q.CreatedAfter > 0 && q.CreatedBefore > 0 && q.CreatedAfter > q.CreatedBefore) ||
		!slices.Contains([]string{"", "all", "mine"}, q.Scope) ||
		!slices.Contains([]string{"", "admin", "employee", "self"}, q.Source) ||
		!slices.Contains([]string{"", "detail", "summary", "both"}, q.Mode) ||
		!slices.Contains([]string{"", LogExportStatusPending, LogExportStatusRunning, LogExportStatusReady, LogExportStatusFailed, LogExportStatusCanceled}, q.Status) {
		return ErrLogExportListQuery
	}
	if q.JobID != "" {
		if _, err := uuid.Parse(q.JobID); err != nil {
			return ErrLogExportListQuery
		}
	}
	return nil
}

func (q LogExportListQuery) Matches(job *LogExportJob) bool {
	if (q.CreatorID > 0 && job.UserID != q.CreatorID) || (q.JobID != "" && job.JobID != q.JobID) ||
		(q.Status != "" && job.Status != q.Status) ||
		(q.CreatedAfter > 0 && job.CreatedAt < q.CreatedAfter) || (q.CreatedBefore > 0 && job.CreatedAt > q.CreatedBefore) ||
		(q.CreatorKeyword != "" && !strings.Contains(strings.ToLower(job.Username), strings.ToLower(q.CreatorKeyword))) {
		return false
	}
	if q.Source != "" && job.ExportSource() != q.Source {
		return false
	}
	mode := job.Mode
	if mode == "" {
		mode = LogExportModeDetail
	}
	if q.Mode != "" && mode != q.Mode {
		return false
	}
	if q.CustomerID > 0 && !job.IsSelfExportFor(q.CustomerID) &&
		(job.EmployeeScope == nil || !slices.Contains(job.EmployeeScope.CustomerIDs, q.CustomerID)) {
		return false
	}
	return true
}

func (job *LogExportJob) ExportSource() string {
	if job.EmployeeScope != nil {
		return "employee"
	}
	if job.SelfExport {
		return "self"
	}
	return "admin"
}

// LogExportAccess is request-local. Customers must be loaded from the current DB,
// never supplied by the client or retained across requests.
type LogExportAccess struct {
	AuditRead           bool
	AuditExport         bool
	AuditSecurityExport bool
	UserID              int
	Role                int
	Scope               string
	Customers           map[int]bool
}

func (a *LogExportAccess) LoadCustomers(ctx context.Context, jobs []*LogExportJob, query LogExportListQuery) error {
	if a.Scope != "employee" {
		return nil
	}
	if err := AuthorizeEmployeeExport(ctx, a.UserID); err != nil {
		return err
	}
	ids := make([]int, 0, len(jobs)+2)
	for _, job := range jobs {
		if job.IsSelfExportFor(job.UserID) {
			ids = append(ids, job.UserID)
		}
	}
	if query.CustomerID > 0 {
		ids = append(ids, query.CustomerID)
	}
	if query.CreatorID > 0 && query.CreatorID != a.UserID {
		ids = append(ids, query.CreatorID)
	}
	a.Customers = make(map[int]bool)
	if len(ids) == 0 {
		return nil
	}
	var customers []int
	if err := DB.WithContext(ctx).Model(&User{}).Where("id IN ? AND inviter_id = ? AND role = ?", ids, a.UserID, common.RoleCommonUser).Pluck("id", &customers).Error; err != nil {
		return err
	}
	for _, id := range customers {
		a.Customers[id] = true
	}
	if (query.CustomerID > 0 && !a.Customers[query.CustomerID]) ||
		(query.CreatorID > 0 && query.CreatorID != a.UserID && !a.Customers[query.CreatorID]) {
		return ErrEmployeeExportAccess
	}
	return nil
}

func (a LogExportAccess) Permissions(job *LogExportJob) (view, operate bool) {
	if a.UserID <= 0 {
		return false, false
	}
	if LogExportHasRawColumn(job.Columns) {
		ok := job.EffectiveDataSource() == LogExportDataUsage && (a.Scope == "admin" || a.Scope == "usage_admin") &&
			a.Role >= common.RoleRootUser && job.CreatorRole >= common.RoleRootUser && !job.SelfExport && job.EmployeeScope == nil
		return ok, ok
	}
	if job.EffectiveDataSource() == LogExportDataAudit {
		if job.AuditFilters == nil || job.EmployeeScope != nil {
			return false, false
		}
		if a.Scope == "audit_self" {
			ok := job.IsSelfExportFor(a.UserID) && job.AuditFilters.SelfView && job.AuditFilters.UserId == a.UserID && job.AuditFilters.IPRisk == ""
			return ok, ok
		}
		ok := a.Scope == "audit_admin" && a.Role >= common.RoleAdminUser && a.AuditRead && a.AuditExport && !job.SelfExport && !job.AuditFilters.SelfView &&
			(job.CreatorRole < common.RoleRootUser || a.Role >= common.RoleRootUser) && (job.AuditFilters.IPRisk == "" || a.AuditSecurityExport)
		return ok, ok
	}
	if job.EffectiveDataSource() == LogExportDataQuota {
		if job.QuotaFilters == nil || job.SelfExport || job.GroupRatioOverride != nil || ValidateQuotaExportShape(job) != nil {
			return false, false
		}
		if quotaExportHasRootColumn(job.Columns) && (job.CreatorRole < common.RoleRootUser || a.Role < common.RoleRootUser) {
			return false, false
		}
		if a.Scope == "employee" {
			ok := job.EmployeeScope != nil && job.UserID == a.UserID && len(job.EmployeeScope.CustomerIDs) > 0 &&
				job.QuotaFilters.UserID == nil && job.QuotaFilters.Username == "" && job.QuotaFilters.TokenID == nil && job.QuotaFilters.NodeName == "" &&
				!slices.Contains(job.Columns, "node_name")
			return ok, ok
		}
		if a.Scope != "quota_admin" || a.Role < common.RoleAdminUser {
			return false, false
		}
		return true, true
	}
	if job.EffectiveDataSource() != LogExportDataUsage {
		return false, false
	}
	switch a.Scope {
	case "admin", "usage_admin":
		return a.Role >= common.RoleAdminUser, a.Role >= common.RoleAdminUser
	case "self", "usage_self":
		return job.IsSelfExportFor(a.UserID), job.IsSelfExportFor(a.UserID)
	case "employee":
		if job.UserID == a.UserID && job.EmployeeScope != nil {
			return true, true
		}
		if job.IsSelfExportFor(job.UserID) && a.Customers[job.UserID] {
			return true, operation_setting.GetLogExportSetting().EmployeeCustomerManageEnabled
		}
	}
	return false, false
}

// CanReadData is stricter than task management: a demoted account may still
// remove its own audit export, but cannot read data generated at its old role.
func (a LogExportAccess) CanReadData(job *LogExportJob) bool {
	_, operate := a.Permissions(job)
	return operate && job.HasCurrentAuditProjection() &&
		(job.EffectiveDataSource() != LogExportDataAudit || a.Role >= job.CreatorRole)
}

type ManagedLogExportJob struct {
	*LogExportJob
	Source      string `json:"source"`
	CanDownload bool   `json:"can_download"`
	CanCancel   bool   `json:"can_cancel"`
	CanDelete   bool   `json:"can_delete"`
	ExpiresAt   int64  `json:"expires_at,omitempty"`
}

func (a LogExportAccess) PublicJob(job *LogExportJob) *ManagedLogExportJob {
	view, operate := a.Permissions(job)
	if !view {
		return nil
	}
	public := job.PublicView()
	public.NodeName = ""
	if job.UserID != a.UserID {
		public.Filters = LogExportFilter{StartTimestamp: job.Filters.StartTimestamp, EndTimestamp: job.Filters.EndTimestamp}
		public.Columns = nil
		public.SummaryDims = nil
		public.EmployeeScope = nil
		public.Options = LogExportOptions{}
		public.Lang = ""
		public.CreatorRole = 0
		public.AuditFilters = nil
		public.QuotaFilters = nil
	}
	// Old restart errors may contain implementation details. Only stable codes leave the server.
	if public.Error != "" && !slices.Contains([]string{"disk_full", "too_many_parts", "timeout", "too_many_groups", "internal", "reprice_failed", "access_changed", "risk_changed"}, public.Error) {
		public.Error = "internal"
	}
	return &ManagedLogExportJob{LogExportJob: public, Source: job.ExportSource(),
		CanDownload: a.CanReadData(job) && job.Status == LogExportStatusReady && len(job.Parts) > 0,
		CanCancel:   operate && !job.IsTerminal(), CanDelete: operate && job.IsTerminal()}
}

type LogExportJobPage struct {
	Jobs       []*ManagedLogExportJob `json:"jobs"`
	NextCursor string                 `json:"next_cursor"`
	HasMore    bool                   `json:"has_more"`
}

// CancelOrDeleteManagedLogExportJob reports storage failures to the management UI.
// Active jobs are canceled through the existing signal; only terminal files are removed.
func CancelOrDeleteManagedLogExportJob(ctx context.Context, job *LogExportJob) (bool, error) {
	if !job.IsTerminal() {
		return true, common.RDB.Set(ctx, logExportCancelKeyPfx+job.JobID, "1", time.Hour).Err()
	}
	for _, part := range job.Parts {
		if part.Path == "" {
			continue
		}
		if err := os.Remove(part.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	pipe := common.RDB.TxPipeline()
	pipe.Del(ctx, logExportJobKey(job.JobID), logExportCancelKeyPfx+job.JobID)
	pipe.ZRem(ctx, logExportUserJobsKey(job.UserID), job.JobID)
	pipe.ZRem(ctx, logExportAllJobsKey, job.JobID)
	_, err := pipe.Exec(ctx)
	return false, err
}

type logExportListCursor struct {
	Score  float64 `json:"score"`
	ID     string  `json:"id"`
	Filter string  `json:"filter"`
}

// Binary search in the existing sorted set supports equal scores and deleted cursor
// anchors without OFFSET scans or unbounded reads. At most 201 IDs leave Redis.
const logExportPageScript = `
local lo = 0
local hi = redis.call('ZCARD', KEYS[1])
local score = tonumber(ARGV[1])
local member = ARGV[2]
while lo < hi do
  local mid = math.floor((lo + hi) / 2)
  local item = redis.call('ZREVRANGE', KEYS[1], mid, mid, 'WITHSCORES')
  local value = tonumber(item[2])
  if value > score or (value == score and member ~= '' and item[1] >= member) then
    lo = mid + 1
  else
    hi = mid
  end
end
return redis.call('ZREVRANGE', KEYS[1], lo, lo + 200, 'WITHSCORES')
`

func ListManagedLogExportJobs(ctx context.Context, access LogExportAccess, query LogExportListQuery) (*LogExportJobPage, error) {
	if err := query.Validate(); err != nil {
		return nil, err
	}
	self := slices.Contains([]string{"self", "usage_self", "audit_self"}, access.Scope)
	if self && query.CreatorID > 0 && query.CreatorID != access.UserID {
		return nil, ErrEmployeeExportAccess
	}
	page := &LogExportJobPage{Jobs: make([]*ManagedLogExportJob, 0)}
	key := logExportAllJobsKey
	if self || query.Scope == "mine" {
		key = logExportUserJobsKey(access.UserID)
	} else if query.CreatorID > 0 {
		key = logExportUserJobsKey(query.CreatorID)
	}
	fingerprintQuery := query
	fingerprintQuery.Cursor = ""
	encoded, err := common.Marshal([]any{access.UserID, access.Scope, fingerprintQuery})
	if err != nil {
		return nil, err
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(encoded))
	// Cursors can point at tasks hidden from this viewer. Encrypt their IDs and
	// authenticate the filter/actor binding rather than exposing base64 metadata.
	cursorKey := sha256.Sum256([]byte("logexport:cursor:v1:" + common.CryptoSecret))
	block, err := aes.NewCipher(cursorKey[:])
	if err != nil {
		return nil, err
	}
	codec, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	cursor := logExportListCursor{Score: 253402300800000, Filter: fingerprint}
	if query.CreatedBefore > 0 {
		cursor.Score = float64(query.CreatedBefore*1000 + 999)
	}
	if query.Cursor != "" {
		data, err := base64.RawURLEncoding.DecodeString(query.Cursor)
		if err != nil {
			return nil, ErrLogExportListQuery
		}
		data, err = codec.Open(nil, nil, data, []byte(fingerprint))
		if err != nil || common.Unmarshal(data, &cursor) != nil || cursor.Filter != fingerprint || cursor.ID == "" || cursor.Score < 0 || cursor.Score > 253402300800000 {
			return nil, ErrLogExportListQuery
		}
	}
	var candidates []*LogExportJob
	var positions []logExportListCursor
	more := false
	if query.JobID != "" {
		job, err := GetLogExportJob(query.JobID)
		if err != nil {
			return nil, err
		}
		if job != nil {
			candidates = append(candidates, job)
		}
	} else {
		items, err := common.RDB.Eval(ctx, logExportPageScript, []string{key}, cursor.Score, cursor.ID).StringSlice()
		if err != nil {
			return nil, err
		}
		more = len(items) > 400
		if more {
			items = items[:400]
		}
		keys := make([]string, 0, len(items)/2)
		for i := 0; i < len(items); i += 2 {
			score, err := strconv.ParseFloat(items[i+1], 64)
			if err != nil {
				return nil, err
			}
			if query.CreatedAfter > 0 && score < float64(query.CreatedAfter*1000) {
				more = false
				break
			}
			keys = append(keys, logExportJobKey(items[i]))
			positions = append(positions, logExportListCursor{Score: score, ID: items[i], Filter: fingerprint})
		}
		if len(keys) > 0 {
			values, err := common.RDB.MGet(ctx, keys...).Result()
			if err != nil {
				return nil, err
			}
			var expired []any
			for i, value := range values {
				if value == nil {
					candidates = append(candidates, nil)
					expired = append(expired, positions[i].ID)
					continue
				}
				raw, ok := value.(string)
				if !ok {
					return nil, errors.New("invalid export task data")
				}
				var job LogExportJob
				if err := common.UnmarshalJsonStr(raw, &job); err != nil {
					return nil, err
				}
				candidates = append(candidates, &job)
			}
			if len(expired) > 0 {
				if err := common.RDB.ZRem(ctx, key, expired...).Err(); err != nil {
					return nil, err
				}
			}
		}
	}
	valid := make([]*LogExportJob, 0, len(candidates))
	for _, job := range candidates {
		if job != nil {
			valid = append(valid, job)
		}
	}
	if err := access.LoadCustomers(ctx, valid, query); err != nil {
		return nil, err
	}
	last := -1
	for i, job := range candidates {
		last = i
		if job == nil || !query.Matches(job) || (query.Scope == "mine" && job.UserID != access.UserID) {
			continue
		}
		public := access.PublicJob(job)
		if public == nil {
			continue
		}
		page.Jobs = append(page.Jobs, public)
		if len(page.Jobs) == query.Limit {
			more = more || i+1 < len(candidates)
			break
		}
	}
	if more && last >= 0 && len(positions) > last {
		data, err := common.Marshal(positions[last])
		if err != nil {
			return nil, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(codec.Seal(nil, nil, data, []byte(fingerprint)))
		page.HasMore = true
	}
	if len(page.Jobs) > 0 {
		// Read the existing keys' lifetimes, including tasks created before this version.
		// A later retention-setting change must not alter their displayed deadlines.
		pipe := common.RDB.Pipeline()
		lifetimes := make([]*redis.DurationCmd, len(page.Jobs))
		for i, job := range page.Jobs {
			lifetimes[i] = pipe.PTTL(ctx, logExportJobKey(job.JobID))
		}
		if _, err := pipe.Exec(ctx); err != nil {
			return nil, err
		}
		now := time.Now()
		for i, lifetime := range lifetimes {
			if lifetime.Val() > 0 {
				page.Jobs[i].ExpiresAt = now.Add(lifetime.Val()).Unix()
			}
		}
	}
	return page, nil
}

// CurrentLogExportAccess is used for bearer download links, which have no session
// middleware. Re-read the account so a role change invalidates existing links.
func CurrentLogExportAccess(ctx context.Context, userID int, scope string) (LogExportAccess, error) {
	var user User
	err := DB.WithContext(ctx).Select("id", "role", "status").Where("id = ?", userID).First(&user).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return LogExportAccess{}, ErrEmployeeExportAccess
	}
	if err != nil {
		return LogExportAccess{}, err
	}
	if user.Status != common.UserStatusEnabled {
		return LogExportAccess{}, ErrEmployeeExportAccess
	}
	return LogExportAccess{UserID: user.Id, Role: user.Role, Scope: scope}, nil
}

// Export download grants are stored server-side; the browser only receives a random token.
type LogExportDownloadGrant struct {
	DataSource string `json:"data_source,omitempty"`
	Version    int    `json:"version"`
	JobID      string `json:"job_id"`
	UserID     int    `json:"user_id"`
	Part       int    `json:"part"`
	Scope      string `json:"scope"`
}

func CreateManagedLogExportDownloadToken(jobID string, userID, part int, scope string) (string, error) {
	return createManagedLogExportDownloadToken(jobID, userID, part, scope, "")
}

func CreateManagedLogExportDownloadTokenForJob(job *LogExportJob, userID, part int, scope string) (string, error) {
	return createManagedLogExportDownloadToken(job.JobID, userID, part, scope, job.EffectiveDataSource())
}

func createManagedLogExportDownloadToken(jobID string, userID, part int, scope, dataSource string) (string, error) {
	grant := LogExportDownloadGrant{Version: 2, JobID: jobID, UserID: userID, Part: part, Scope: scope}
	if scope == "quota_admin" {
		grant.Version, grant.DataSource = 4, LogExportDataQuota
	} else if scope == "employee" && dataSource == LogExportDataQuota {
		grant.Version, grant.DataSource = 5, LogExportDataQuota
	} else if strings.HasPrefix(scope, "audit_") {
		grant.Version, grant.DataSource = 3, LogExportDataAudit
	}
	data, err := common.Marshal(grant)
	if err != nil {
		return "", err
	}
	token := uuid.NewString()
	return token, common.RedisSet(logExportDLTokenKeyPfx+token, string(data), operation_setting.GetLogExportSetting().GetDownloadTokenTTL())
}

func ConsumeManagedLogExportDownloadToken(token string) (*LogExportDownloadGrant, error) {
	ctx, cancel := logExportRedisCtx()
	defer cancel()
	raw, err := common.RDB.Eval(ctx, logExportDownloadTokenScript, []string{logExportDLTokenKeyPfx + token}, int64(operation_setting.GetLogExportSetting().GetDownloadSessionTTL().Seconds())).Text()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	grant := &LogExportDownloadGrant{}
	if strings.HasPrefix(raw, "{") {
		if err := common.UnmarshalJsonStr(raw, grant); err != nil {
			return nil, err
		}
		valid := grant.Version == 2 && grant.DataSource == "" && slices.Contains([]string{"admin", "self", "employee", "usage_admin", "usage_self"}, grant.Scope)
		valid = valid || grant.Version == 3 && grant.DataSource == LogExportDataAudit && slices.Contains([]string{"audit_admin", "audit_self"}, grant.Scope)
		valid = valid || grant.Version == 4 && grant.DataSource == LogExportDataQuota && grant.Scope == "quota_admin"
		valid = valid || grant.Version == 5 && grant.DataSource == LogExportDataQuota && grant.Scope == "employee"
		if !valid || grant.UserID <= 0 || grant.Part < 0 {
			return nil, ErrEmployeeExportAccess
		}
		return grant, nil
	}
	parts := strings.Split(raw, ":")
	if len(parts) != 3 {
		return nil, ErrEmployeeExportAccess
	}
	grant.JobID = parts[0]
	grant.UserID, err = strconv.Atoi(parts[1])
	if err != nil {
		return nil, err
	}
	grant.Part, err = strconv.Atoi(parts[2])
	if err != nil || grant.UserID <= 0 || grant.Part < 0 {
		return nil, ErrEmployeeExportAccess
	}
	return grant, nil
}

func (g *LogExportDownloadGrant) MatchesSource(job *LogExportJob) bool {
	if g.Version < 3 {
		return job.EffectiveDataSource() == LogExportDataUsage
	}
	if g.Version == 4 {
		return g.DataSource == LogExportDataQuota && job.EffectiveDataSource() == LogExportDataQuota && g.Scope == "quota_admin" && !job.SelfExport
	}
	if g.Version == 5 {
		return g.DataSource == LogExportDataQuota && job.EffectiveDataSource() == LogExportDataQuota && g.Scope == "employee" && !job.SelfExport && job.EmployeeScope != nil
	}
	return g.Version == 3 && g.DataSource == LogExportDataAudit && job.EffectiveDataSource() == LogExportDataAudit &&
		((g.Scope == "audit_self" && job.SelfExport) || (g.Scope == "audit_admin" && !job.SelfExport))
}
