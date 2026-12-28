package storage

import (
	"errors"
	"time"

	"github.com/ArturSaleev/MCPBox/internal/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func ChatGPTCallbackAllowed(db *gorm.DB, projectID, clientID uint, original, requested string) bool {
	if original == requested {
		return true
	}
	if !models.IsChatGPTCallback(original) {
		return false
	}
	if requested == models.ChatGPTCallback {
		return true
	}
	if !models.ReviewableChatGPTCallback(requested) {
		return false
	}
	var count int64
	return db.Model(&models.ChatGPTCallbackReview{}).Where("project_id=? AND client_id=? AND original=? AND slot=?", projectID, clientID, original, requested).Count(&count).Error == nil && count == 1
}

func ProposeChatGPTCallback(db *gorm.DB, review models.ChatGPTCallbackReview) error {
	if !models.IsChatGPTCallback(review.Original) || !models.ReviewableChatGPTCallback(review.Candidate) || review.Slot != "" || review.Reference == "" {
		return errors.New("invalid callback proposal")
	}
	return db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "project_id"}, {Name: "client_id"}, {Name: "slot"}}, DoUpdates: clause.AssignmentColumns([]string{"reference", "original", "candidate", "updated_at"})}).Create(&review).Error
}

func ReviewChatGPTCallback(db *gorm.DB, projectID uint, reference string, approve bool) (models.ChatGPTCallbackReview, error) {
	var review models.ChatGPTCallbackReview
	err := db.Transaction(func(tx *gorm.DB) error {
		q := tx.Where("project_id=? AND reference=? AND slot='' AND updated_at > ?", projectID, reference, time.Now().Add(-30*time.Minute))
		if err := q.First(&review).Error; err != nil {
			return err
		}
		if !models.IsChatGPTCallback(review.Original) || !models.ReviewableChatGPTCallback(review.Candidate) {
			return gorm.ErrRecordNotFound
		}
		var count int64
		binding := tx.Table("projects").Where("id=? AND bearer_auth_enabled=?", projectID, true)
		if review.ClientID == 0 {
			binding = binding.Where("oauth_redirect_uri=?", review.Original)
		} else {
			binding = binding.Where("EXISTS (SELECT 1 FROM project_oauth_clients WHERE project_id=? AND id=? AND is_enabled=? AND redirect_uri=?)", projectID, review.ClientID, true, review.Original)
		}
		if err := binding.Count(&count).Error; err != nil {
			return err
		}
		if count != 1 {
			return gorm.ErrRecordNotFound
		}
		if !approve {
			return nil
		}
		result := tx.Model(&models.ChatGPTCallbackReview{}).Where("project_id=? AND reference=? AND slot=''", projectID, reference).Update("slot", review.Candidate)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
	return review, err
}
