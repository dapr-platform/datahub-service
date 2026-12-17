package controllers

import (
	"datahub-service/service/backup"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"
)

// BackupController 备份管理控制器
type BackupController struct {
	backupService *backup.BackupService
}

// NewBackupController 创建备份管理控制器实例
func NewBackupController(backupService *backup.BackupService) *BackupController {
	return &BackupController{
		backupService: backupService,
	}
}

// ListBackupConfigs 获取备份策略列表
func (c *BackupController) ListBackupConfigs(w http.ResponseWriter, r *http.Request) {
	configs, err := c.backupService.ListConfigs()
	if err != nil {
		render.JSON(w, r, InternalErrorResponse("获取备份策略失败", err))
		return
	}
	render.JSON(w, r, SuccessResponse("获取备份策略成功", configs))
}

// CreateBackupConfig 新建备份策略
func (c *BackupController) CreateBackupConfig(w http.ResponseWriter, r *http.Request) {
	var req backup.BackupConfigRequest
	if err := render.DecodeJSON(r.Body, &req); err != nil {
		render.JSON(w, r, BadRequestResponse("请求参数格式错误", err))
		return
	}

	operator := getOperatorFromRequest(r)
	item, err := c.backupService.CreateConfig(&req, operator)
	if err != nil {
		c.renderBackupError(w, r, "创建备份策略失败", err)
		return
	}
	render.JSON(w, r, SuccessResponse("创建备份策略成功", item))
}

// UpdateBackupConfig 修改备份策略
func (c *BackupController) UpdateBackupConfig(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req backup.BackupConfigRequest
	if err := render.DecodeJSON(r.Body, &req); err != nil {
		render.JSON(w, r, BadRequestResponse("请求参数格式错误", err))
		return
	}

	operator := getOperatorFromRequest(r)
	item, err := c.backupService.UpdateConfig(id, &req, operator)
	if err != nil {
		c.renderBackupError(w, r, "更新备份策略失败", err)
		return
	}
	render.JSON(w, r, SuccessResponse("更新备份策略成功", item))
}

// DeleteBackupConfig 删除备份策略
func (c *BackupController) DeleteBackupConfig(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := c.backupService.DeleteConfig(id); err != nil {
		c.renderBackupError(w, r, "删除备份策略失败", err)
		return
	}
	render.JSON(w, r, SuccessResponse("删除成功", nil))
}

// ListBackupRecords 分页查询备份记录
func (c *BackupController) ListBackupRecords(w http.ResponseWriter, r *http.Request) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	size, _ := strconv.Atoi(r.URL.Query().Get("size"))

	filter := backup.BackupRecordFilter{
		Page:       page,
		Size:       size,
		ConfigID:   r.URL.Query().Get("config_id"),
		Status:     r.URL.Query().Get("status"),
		BackupType: r.URL.Query().Get("backup_type"),
		StartDate:  r.URL.Query().Get("start_date"),
		EndDate:    r.URL.Query().Get("end_date"),
	}

	resp, err := c.backupService.ListRecords(filter)
	if err != nil {
		render.JSON(w, r, InternalErrorResponse("获取备份记录失败", err))
		return
	}
	render.JSON(w, r, SuccessResponse("获取备份记录成功", resp))
}

// GetBackupRecord 获取备份记录详情
func (c *BackupController) GetBackupRecord(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	item, err := c.backupService.GetRecord(id)
	if err != nil {
		c.renderBackupError(w, r, "获取备份记录失败", err)
		return
	}
	render.JSON(w, r, SuccessResponse("获取备份记录成功", item))
}

// TriggerBackup 手动触发备份
func (c *BackupController) TriggerBackup(w http.ResponseWriter, r *http.Request) {
	var req backup.TriggerBackupRequest
	if err := render.DecodeJSON(r.Body, &req); err != nil {
		render.JSON(w, r, BadRequestResponse("请求参数格式错误", err))
		return
	}
	if req.ConfigID == "" {
		render.JSON(w, r, BadRequestResponse("config_id 不能为空", nil))
		return
	}

	operator := getOperatorFromRequest(r)
	item, err := c.backupService.TriggerBackup(req.ConfigID, operator)
	if err != nil {
		c.renderBackupError(w, r, "触发备份失败", err)
		return
	}
	render.JSON(w, r, SuccessResponse("已提交备份任务，将在 1 分钟内开始执行", item))
}

// GetBackupOverview 获取备份总览
func (c *BackupController) GetBackupOverview(w http.ResponseWriter, r *http.Request) {
	overview, err := c.backupService.GetOverview()
	if err != nil {
		render.JSON(w, r, InternalErrorResponse("获取备份总览失败", err))
		return
	}
	render.JSON(w, r, SuccessResponse("获取成功", overview))
}

func (c *BackupController) renderBackupError(w http.ResponseWriter, r *http.Request, defaultMsg string, err error) {
	switch {
	case errors.Is(err, backup.ErrBackupConfigNotFound), errors.Is(err, backup.ErrBackupRecordNotFound):
		render.JSON(w, r, NotFoundResponse(err.Error(), nil))
	case errors.Is(err, backup.ErrBackupConflict):
		render.JSON(w, r, ConflictResponse(err.Error(), nil))
	case errors.Is(err, backup.ErrBackupValidation):
		render.JSON(w, r, BadRequestResponse(err.Error(), nil))
	default:
		render.JSON(w, r, InternalErrorResponse(defaultMsg, err))
	}
}
