package main

import (
	"errors"
	"net/http"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (s *Server) sunnyEnsureDefaultGroup() uint {
	group, _ := ensureSunnyGroup(s.db, defaultGroupName)
	return group.ID
}

func ensureSunnyGroup(db *gorm.DB, name string) (SunnyMailboxGroup, error) {
	var group SunnyMailboxGroup
	if err := db.Where("name = ?", name).Limit(1).Find(&group).Error; err != nil || group.ID != 0 {
		return group, err
	}
	group.Name = name
	result := db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "name"}}, DoNothing: true}).Create(&group)
	if result.Error != nil {
		return group, result.Error
	}
	if result.RowsAffected == 0 {
		err := db.Where("name = ?", name).First(&group).Error
		return group, err
	}
	return group, nil
}

func serializeSunnyGroup(g SunnyMailboxGroup, count int64) map[string]any {
	return map[string]any{"id": g.ID, "name": g.Name, "description": g.Description, "mailbox_count": count, "created_at": formatTime(g.CreatedAt), "updated_at": formatTime(g.UpdatedAt)}
}

func (s *Server) sunnyMailboxGroups(w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) == 0 && r.Method == http.MethodGet {
		group, err := ensureSunnyGroup(s.db, defaultGroupName)
		if err != nil {
			writeError(w, 500, err.Error())
			return
		}
		var rows []struct {
			SunnyMailboxGroup
			MailboxCount int64
		}
		counts := s.db.Model(&SunnyMailbox{}).Select("group_id, count(*) AS mailbox_count").Group("group_id")
		if err := s.db.Table("sunny_mailbox_groups AS g").Select("g.*, coalesce(m.mailbox_count,0) AS mailbox_count").
			Joins("LEFT JOIN (?) AS m ON m.group_id=g.id", counts).
			Order(clause.OrderBy{Expression: clause.Expr{SQL: "CASE WHEN g.id = ? THEN 0 ELSE 1 END, g.created_at DESC, g.id DESC", Vars: []any{group.ID}}}).Scan(&rows).Error; err != nil {
			writeError(w, 500, err.Error())
			return
		}
		items := make([]map[string]any, 0, len(rows))
		for _, row := range rows {
			items = append(items, serializeSunnyGroup(row.SunnyMailboxGroup, row.MailboxCount))
		}
		writeJSON(w, 200, map[string]any{"items": items})
		return
	}
	if len(parts) == 0 && r.Method == http.MethodPost {
		body, err := parseIdentityBody(r)
		if err != nil || text(body["name"]) == "" {
			writeError(w, 400, "请输入邮箱分组名称")
			return
		}
		group := SunnyMailboxGroup{Name: text(body["name"]), Description: text(body["description"])}
		if err := s.db.Create(&group).Error; err != nil {
			writeSunnyGroupError(w, err)
			return
		}
		writeJSON(w, 200, serializeSunnyGroup(group, 0))
		return
	}
	if len(parts) != 1 || (r.Method != http.MethodPut && r.Method != http.MethodDelete) {
		writeError(w, 404, "not found")
		return
	}
	id := intValue(parts[0], 0)
	if id <= 0 {
		writeError(w, 400, "invalid group id")
		return
	}
	var body map[string]any
	if r.Method == http.MethodPut {
		var err error
		body, err = parseIdentityBody(r)
		if err != nil {
			writeError(w, 400, err.Error())
			return
		}
		if name, ok := body["name"]; ok && text(name) == "" {
			writeError(w, 400, "请输入邮箱分组名称")
			return
		}
	}
	var group SunnyMailboxGroup
	var count int64
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&group, id).Error; err != nil {
			return err
		}
		name := fallback(text(body["name"]), group.Name)
		if group.Name == defaultGroupName && (r.Method == http.MethodDelete || name != group.Name) {
			return errSunnyDefaultGroup
		}
		if err := tx.Model(&SunnyMailbox{}).Where("group_id = ?", id).Count(&count).Error; err != nil {
			return err
		}
		if r.Method == http.MethodDelete {
			if count > 0 {
				return errSunnyGroupNotEmpty
			}
			return tx.Delete(&group).Error
		}
		renamed := name != group.Name
		group.Name = name
		if description, ok := body["description"]; ok {
			group.Description = text(description)
		}
		if err := tx.Model(&group).Select("name", "description", "updated_at").Updates(&group).Error; err != nil {
			return err
		}
		if !renamed {
			return nil
		}
		if unifiedSunnyIdentities(tx) {
			return tx.Table("sunny_identities").Where("group_id = ? AND mailbox_id IS NOT NULL", id).UpdateColumn("group_name", name).Error
		}
		owners := tx.Model(&SunnyMailbox{}).Select("id").Where("group_id = ?", id)
		return tx.Model(&SunnyAccount{}).Where("mailbox_id IN (?)", owners).UpdateColumn("group_name", name).Error
	})
	if errors.Is(err, errSunnyGroupNotEmpty) {
		writeJSON(w, 409, map[string]any{"error": "mailbox_group_not_empty", "detail": err.Error(), "mailbox_count": count})
		return
	}
	if err != nil {
		writeSunnyGroupError(w, err)
		return
	}
	if r.Method == http.MethodDelete {
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	writeJSON(w, 200, serializeSunnyGroup(group, count))
}

var errSunnyDefaultGroup = errors.New("默认分组不能改名或删除")
var errSunnyGroupNotEmpty = errors.New("该邮箱分组下存在邮箱账户，请移除后再删除分组")

func sunnyUniqueConflict(err error) bool {
	var pgErr interface{ SQLState() string }
	return errors.Is(err, gorm.ErrDuplicatedKey) || (errors.As(err, &pgErr) && pgErr.SQLState() == "23505") || strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func writeSunnyGroupError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		writeError(w, 404, "group not found")
	case errors.Is(err, errSunnyDefaultGroup):
		writeJSON(w, 409, map[string]any{"error": "default_mailbox_group", "detail": err.Error()})
	case sunnyUniqueConflict(err):
		writeJSON(w, 409, map[string]any{"error": "mailbox_group_name_conflict", "detail": "邮箱分组名称已存在"})
	default:
		writeError(w, 500, err.Error())
	}
}
