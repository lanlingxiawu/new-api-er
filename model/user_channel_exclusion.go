package model

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

const MaxUserChannelExclusions = 256
const MaxUserChannelExclusionBytes = 8192

var ErrInvalidUserChannelExclusions = errors.New("invalid user channel exclusions")

// The relation is authoritative; User.ExcludedChannelIDs is its cached projection.
type UserChannelExclusion struct {
	UserID    int `gorm:"primaryKey;autoIncrement:false;index:idx_exclusion_channel_user,priority:2"`
	ChannelID int `gorm:"primaryKey;autoIncrement:false;index:idx_exclusion_channel_user,priority:1"`
}

func ParseUserChannelExclusions(raw string) ([]int, error) {
	if len(raw) > MaxUserChannelExclusionBytes {
		return nil, ErrInvalidUserChannelExclusions
	}
	if raw == "" || raw == "[]" {
		return nil, nil
	} // Legacy SQL NULL / empty projection.
	if strings.TrimSpace(raw) == "null" {
		return nil, ErrInvalidUserChannelExclusions
	}
	var ids []int
	if err := common.UnmarshalJsonStr(raw, &ids); err != nil || ids == nil || len(ids) > MaxUserChannelExclusions {
		return nil, ErrInvalidUserChannelExclusions
	}
	for _, id := range ids {
		if id <= 0 {
			return nil, ErrInvalidUserChannelExclusions
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// ReplaceUserChannelExclusions runs inside the admin user-edit transaction.
// Channel locks serialize existence checks against deletion; the user profile
// update in the same transaction fences concurrent projection rebuilds.
func ReplaceUserChannelExclusions(tx *gorm.DB, userID int, ids []int) (kept, removed []int, err error) {
	_, kept, removed, err = replaceUserChannelExclusions(tx, userID, 0, false, ids)
	return kept, removed, err
}

func replaceUserChannelExclusions(tx *gorm.DB, userID, operatorRole int, checkRole bool, ids []int) (user User, kept, removed []int, err error) {
	kept = make([]int, 0, len(ids))
	if len(ids) > 0 {
		err = lockForUpdate(tx).Model(&Channel{}).Where("id IN ?", ids).Order("id").Pluck("id", &kept).Error
		if err != nil {
			return User{}, nil, nil, err
		}
	}
	for _, id := range ids {
		if _, found := slices.BinarySearch(kept, id); !found {
			removed = append(removed, id)
		}
	}
	// Serialize two editors even when their channel sets are disjoint and the
	// existing relation set is empty (no relation rows exist to lock yet).
	if err = lockForUpdate(tx).Select("id", "username", "role", "excluded_channel_ids").First(&user, userID).Error; err != nil {
		return User{}, nil, nil, err
	}
	if checkRole && operatorRole != common.RoleRootUser && operatorRole <= user.Role {
		return User{}, nil, nil, ErrUserQuotaPermission
	}
	if err = tx.Where("user_id = ?", userID).Delete(&UserChannelExclusion{}).Error; err != nil {
		return User{}, nil, nil, err
	}
	if len(kept) > 0 {
		rows := make([]UserChannelExclusion, len(kept))
		for i, id := range kept {
			rows[i] = UserChannelExclusion{UserID: userID, ChannelID: id}
		}
		err = tx.CreateInBatches(rows, 100).Error
	}
	return user, kept, removed, err
}

// UserChannelExclusionChange is the committed exclusion list for one user.
// Before and After are the stored projection, including an empty list as "[]".
type UserChannelExclusionChange struct {
	UserID                    int
	Username                  string
	UserRole                  int
	Before                    string
	After                     string
	ExcludedChannelIDs        []int
	RemovedExcludedChannelIDs []int
}

func normalizeUserChannelExclusionIDs(ids []int) ([]int, error) {
	if ids == nil || len(ids) > MaxUserChannelExclusions {
		return nil, ErrInvalidUserChannelExclusions
	}
	normalized := slices.Clone(ids)
	for _, id := range normalized {
		if id <= 0 {
			return nil, ErrInvalidUserChannelExclusions
		}
	}
	slices.Sort(normalized)
	return slices.Compact(normalized), nil
}

// UpdateUserChannelExclusions replaces one user's exclusion list. The caller
// submits the complete set: an added ID is excluded, an omitted ID is removed,
// and an empty list clears the policy. Missing channels are dropped, not created.
func UpdateUserChannelExclusions(ctx context.Context, userID, operatorRole int, ids []int) (*UserChannelExclusionChange, error) {
	if userID <= 0 {
		return nil, gorm.ErrRecordNotFound
	}
	if operatorRole < common.RoleAdminUser {
		return nil, ErrUserQuotaPermission
	}
	normalized, err := normalizeUserChannelExclusionIDs(ids)
	if err != nil {
		return nil, err
	}
	// Fast fail before taking channel FOR UPDATE locks on unauthorized or missing targets.
	var preview User
	if err := DB.WithContext(ctx).Select("id", "role").First(&preview, userID).Error; err != nil {
		return nil, err
	}
	if operatorRole != common.RoleRootUser && operatorRole <= preview.Role {
		return nil, ErrUserQuotaPermission
	}
	var change UserChannelExclusionChange
	err = DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		user, kept, removed, err := replaceUserChannelExclusions(tx, userID, operatorRole, true, normalized)
		if err != nil {
			return err
		}
		if kept == nil {
			kept = []int{}
		}
		raw, err := common.Marshal(kept)
		if err != nil {
			return err
		}
		after := string(raw)
		if removed == nil {
			removed = []int{}
		}
		change = UserChannelExclusionChange{
			UserID: user.Id, Username: user.Username, UserRole: user.Role,
			Before: user.ExcludedChannelIDs, After: after,
			ExcludedChannelIDs: kept, RemovedExcludedChannelIDs: removed,
		}
		if user.ExcludedChannelIDs == after {
			return nil
		}
		return tx.Model(&User{}).Where("id = ?", userID).Updates(map[string]any{
			"excluded_channel_ids": after, "profile_version": gorm.Expr("profile_version + ?", 1),
		}).Error
	})
	if err != nil {
		return nil, err
	}
	return &change, nil
}
