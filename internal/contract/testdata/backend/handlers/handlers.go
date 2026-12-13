package handlers

import (
	"encoding/json"
	"net/http"

	"github.com/gin-gonic/gin"
)

type Handler struct{}

type Base struct {
	OrgID int `json:"org_id"`
}

type InviteRequest struct {
	Base
	Email     string `json:"email" validate:"required,email"`
	Role      string `json:"role"`
	TeamID    int    `json:"team_id"`
	SendEmail bool   `json:"send_email"`
}

func (h *Handler) CreateInvite(w http.ResponseWriter, r *http.Request) {
	var req InviteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
	}
}

type OrderRequest struct {
	Items []OrderItem `json:"items" binding:"required"`
	Note  string      `json:"note"`
}

type OrderItem struct {
	SKU string `json:"sku"`
	Qty int    `json:"qty"`
}

func (h *Handler) CreateOrder(c *gin.Context) {
	var req OrderRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, err)
	}
}

type Tags []string

func SaveTags(w http.ResponseWriter, r *http.Request) {
	var tags Tags
	_ = json.NewDecoder(r.Body).Decode(&tags)
}
