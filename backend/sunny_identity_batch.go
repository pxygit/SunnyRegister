package main

import (
	"errors"
	"net/http"
	"slices"
	"time"

	"gorm.io/gorm"
)

var errSunnyStaleSelection = errors.New("部分记录已删除或不再存在，本次未执行任何修改，请刷新后重新选择")

func sunnySelectionIDs(raw any) ([]uint, error) {
	values, ok := raw.([]any)
	if !ok || len(values) == 0 {
		return nil, errors.New("请选择记录")
	}
	ids := uintSlice(values)
	if len(ids) != len(values) {
		return nil, errors.New("选择中存在无效的记录 ID")
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func sunnyMailboxBatchFields(changes map[string]any) (map[string]any, error) {
	if len(changes) == 0 {
		return nil, errors.New("请至少选择一项需要修改的字段")
	}
	if err := normalizeSunnyIdentityForm(changes); err != nil {
		return nil, err
	}
	fields := map[string]any{"updated_at": time.Now()}
	for name, value := range changes {
		switch name {
		case "group_id":
			id := intValue(value, 0)
			if id <= 0 {
				return nil, errSunnyMissingGroup
			}
			fields[name] = id
		case "enabled", "status":
			fields[name] = value
		case "plan_type":
			fields["account_type"] = value
		default:
			return nil, errors.New("不支持批量修改该字段")
		}
	}
	return fields, nil
}

func sunnyEditablePlan(plan string) bool {
	switch plan {
	case "free", "plus", "k12", "team", "pro":
		return true
	}
	return false
}

// Every selected public ID must be affected exactly once. Keep chunks in one
// transaction so a stale selection cannot leave a half-deleted/half-edited list.
func (s *Server) sunnyIdentityBatch(w http.ResponseWriter, r *http.Request, resource, action string) {
	body, err := parseIdentityBody(r)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	ids, err := sunnySelectionIDs(body[resource+"_ids"])
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	var fields map[string]any
	if action == "batch-update" {
		changes, _ := body["changes"].(map[string]any)
		fields, err = sunnyMailboxBatchFields(changes)
		if err != nil {
			writeError(w, 400, err.Error())
			return
		}
	}
	err = s.db.Transaction(func(tx *gorm.DB) error {
		if gid, ok := fields["group_id"].(int); ok {
			group, err := sunnyGroupForWrite(tx, gid)
			if err != nil {
				return err
			}
			if unifiedSunnyIdentities(tx) {
				fields["group_name"] = group.Name
			}
		}
		for chunk := range slices.Chunk(ids, 1000) {
			if err := applySunnyIdentityBatch(tx, resource, chunk, fields); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, errSunnyStaleSelection) {
			status = http.StatusConflict
		}
		if errors.Is(err, errSunnyMissingGroup) {
			status = http.StatusBadRequest
		}
		writeError(w, status, err.Error())
		return
	}
	key := "deleted"
	if fields != nil {
		key = "updated"
	}
	writeJSON(w, 200, map[string]any{"ok": true, key: len(ids)})
}

func applySunnyIdentityBatch(tx *gorm.DB, resource string, ids []uint, fields map[string]any) error {
	var result *gorm.DB
	switch {
	case resource == "session":
		if !unifiedSunnyIdentities(tx) {
			var rows []SunnySession
			if err := tx.Where("id IN ?", ids).Find(&rows).Error; err != nil {
				return err
			}
			if len(rows) != len(ids) {
				return errSunnyStaleSelection
			}
			for _, row := range rows {
				if err := deleteSunnySessionCascade(tx, row); err != nil {
					return err
				}
			}
			return nil
		}
		// The view's DELETE trigger detaches the session and retains its mailbox.
		result = tx.Where("id IN ?", ids).Delete(&SunnySession{})
	case fields != nil:
		if unifiedSunnyIdentities(tx) {
			result = tx.Table("sunny_identities").Where("mailbox_id IN ?", ids).Updates(fields)
		} else {
			result = tx.Model(&SunnyMailbox{}).Where("id IN ?", ids).Updates(fields)
		}
	default:
		if !unifiedSunnyIdentities(tx) {
			var rows []SunnyMailbox
			if err := tx.Where("id IN ?", ids).Find(&rows).Error; err != nil {
				return err
			}
			if len(rows) != len(ids) {
				return errSunnyStaleSelection
			}
			for _, row := range rows {
				if err := deleteSunnyMailboxCascade(tx, row); err != nil {
					return err
				}
			}
			return nil
		}
		if err := tx.Where("mailbox_id IN ?", ids).Delete(&SunnyMailboxLease{}).Error; err != nil {
			return err
		}
		result = tx.Where("id IN ?", ids).Delete(&SunnyMailbox{})
	}
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != int64(len(ids)) {
		return errSunnyStaleSelection
	}
	return nil
}
