/*
 * @module service/datasource/mysql
 * @description MySQL数据源实现，支持MySQL 5.7/8.0连接池、DSN安全转义和SQL查询操作
 * @architecture 连接池模式 - 管理MySQL数据库连接的生命周期
 * @documentReference service/meta/datasource.go
 * @stateFlow MySQL连接生命周期：初始化连接池 -> 获取连接 -> 执行SQL -> 归还连接 -> 关闭连接池
 * @rules 常驻数据源，使用mysql.NewConfig().FormatDSN()安全处理密码中的特殊字符
 * @dependencies database/sql, github.com/go-sql-driver/mysql, context
 * @refs interface.go, base.go, postgresql.go
 */

package datasource

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"datahub-service/service/meta"
	"datahub-service/service/models"

	mysqlDriver "github.com/go-sql-driver/mysql"
)

// MySQLDataSource MySQL数据源实现
type MySQLDataSource struct {
	*BaseDataSource
	db           *sql.DB
	dsn          string
	maxConns     int
	maxIdleConns int
	connTimeout  time.Duration
}

// NewMySQLDataSource 创建MySQL数据源
func NewMySQLDataSource() DataSourceInterface {
	base := NewBaseDataSource(meta.DataSourceTypeDBMySQL, true) // MySQL是常驻数据源
	return &MySQLDataSource{
		BaseDataSource: base,
		maxConns:       100,
		maxIdleConns:   10,
		connTimeout:    30 * time.Second,
	}
}

// Init 初始化MySQL数据源
func (m *MySQLDataSource) Init(ctx context.Context, ds *models.DataSource) error {
	if err := m.BaseDataSource.Init(ctx, ds); err != nil {
		return err
	}

	// 解析连接配置
	config := ds.ConnectionConfig
	if config == nil {
		return fmt.Errorf("连接配置不能为空")
	}

	// 先解析参数配置，以便connTimeout在构建DSN时生效
	if params := ds.ParamsConfig; params != nil {
		m.parseParamsConfig(params)
	}

	// 构建DSN连接字符串
	dsn, err := m.buildDSN(config)
	if err != nil {
		return fmt.Errorf("构建MySQL连接字符串失败: %v", err)
	}
	m.dsn = dsn

	return nil
}

// Start 启动MySQL数据源
func (m *MySQLDataSource) Start(ctx context.Context) error {
	if err := m.BaseDataSource.Start(ctx); err != nil {
		return err
	}

	// 创建数据库连接
	db, err := sql.Open("mysql", m.dsn)
	if err != nil {
		return fmt.Errorf("创建MySQL数据库连接失败: %v", err)
	}

	// 设置连接池参数
	db.SetMaxOpenConns(m.maxConns)
	db.SetMaxIdleConns(m.maxIdleConns)
	db.SetConnMaxLifetime(30 * time.Minute)

	// 测试连接
	pingCtx, cancel := context.WithTimeout(ctx, m.connTimeout)
	defer cancel()

	if err := db.PingContext(pingCtx); err != nil {
		db.Close()
		return fmt.Errorf("MySQL数据库连接测试失败: %v", err)
	}

	m.db = db
	return nil
}

// Execute 执行MySQL操作
func (m *MySQLDataSource) Execute(ctx context.Context, request *ExecuteRequest) (*ExecuteResponse, error) {
	startTime := time.Now()
	response := &ExecuteResponse{
		Success:   false,
		Timestamp: startTime,
		Metadata:  make(map[string]interface{}),
	}

	// 检查数据源状态
	if !m.IsInitialized() || !m.IsStarted() {
		response.Error = "数据源未启动"
		response.Duration = time.Since(startTime)
		return response, fmt.Errorf("数据源未启动")
	}

	// 如果启用了脚本执行，优先使用脚本
	ds := m.GetDataSource()
	if ds.ScriptEnabled && ds.Script != "" {
		return m.BaseDataSource.Execute(ctx, request)
	}

	// 默认SQL执行处理
	return m.executeSQLQuery(ctx, request)
}

// Stop 停止MySQL数据源
func (m *MySQLDataSource) Stop(ctx context.Context) error {
	if m.db != nil {
		if err := m.db.Close(); err != nil {
			return fmt.Errorf("关闭MySQL数据库连接失败: %v", err)
		}
		m.db = nil
	}

	return m.BaseDataSource.Stop(ctx)
}

// HealthCheck MySQL健康检查
func (m *MySQLDataSource) HealthCheck(ctx context.Context) (*HealthStatus, error) {
	baseStatus, err := m.BaseDataSource.HealthCheck(ctx)
	if err != nil {
		return baseStatus, err
	}

	// 如果基础检查失败，直接返回
	if baseStatus.Status != "online" {
		return baseStatus, nil
	}

	startTime := time.Now()

	// 如果是常驻数据源且已启动，使用现有连接
	if m.db != nil {
		if err := m.db.PingContext(ctx); err != nil {
			baseStatus.Status = "error"
			baseStatus.Message = fmt.Sprintf("MySQL数据库连接测试失败: %v", err)
		} else {
			stats := m.db.Stats()
			baseStatus.Details["connection_pool"] = map[string]interface{}{
				"max_open_connections": stats.MaxOpenConnections,
				"open_connections":     stats.OpenConnections,
				"in_use_connections":   stats.InUse,
				"idle_connections":     stats.Idle,
				"wait_count":           stats.WaitCount,
				"wait_duration":        stats.WaitDuration,
				"max_idle_closed":      stats.MaxIdleClosed,
				"max_idle_time_closed": stats.MaxIdleTimeClosed,
				"max_lifetime_closed":  stats.MaxLifetimeClosed,
			}
		}
	} else {
		// 对于非常驻数据源（测试模式），创建临时连接进行测试
		if !m.IsResident() && m.dsn != "" {
			baseStatus.Details["connection_string_length"] = len(m.dsn)
			baseStatus.Details["connection_timeout"] = m.connTimeout.String()

			tempDB, err := sql.Open("mysql", m.dsn)
			if err != nil {
				baseStatus.Status = "error"
				baseStatus.Message = fmt.Sprintf("创建临时MySQL连接失败: %v", err)
				baseStatus.Details["error_type"] = "sql_open_failed"
			} else {
				testTimeout := 10 * time.Second
				if m.connTimeout < testTimeout {
					testTimeout = m.connTimeout
				}
				testCtx, cancel := context.WithTimeout(ctx, testTimeout)
				defer cancel()

				tempDB.SetMaxOpenConns(1)
				tempDB.SetMaxIdleConns(0)
				tempDB.SetConnMaxLifetime(testTimeout)

				if err := tempDB.PingContext(testCtx); err != nil {
					baseStatus.Status = "error"
					baseStatus.Message = fmt.Sprintf("MySQL数据库连接测试失败: %v", err)
					baseStatus.Details["error_type"] = "ping_failed"
					baseStatus.Details["original_error"] = err.Error()
				} else {
					baseStatus.Message = "MySQL数据库连接测试成功（临时连接）"
					baseStatus.Details["test_mode"] = "temporary_connection"
					baseStatus.Details["test_timeout"] = testTimeout.String()
				}

				tempDB.Close()
			}
		} else {
			baseStatus.Status = "offline"
			baseStatus.Message = "MySQL数据库连接未建立"
		}
	}

	baseStatus.ResponseTime = time.Since(startTime)
	return baseStatus, nil
}

// buildDSN 使用 mysql.NewConfig().FormatDSN() 安全构建MySQL DSN
func (m *MySQLDataSource) buildDSN(config map[string]interface{}) (string, error) {
	host, ok := config[meta.DataSourceFieldHost].(string)
	if !ok || strings.TrimSpace(host) == "" {
		return "", fmt.Errorf("主机地址不能为空")
	}

	port := 3306
	if rawPort, exists := config[meta.DataSourceFieldPort]; exists && rawPort != nil {
		switch v := rawPort.(type) {
		case float64:
			port = int(v)
		case int:
			port = v
		case int64:
			port = int(v)
		case string:
			if parsed, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && parsed > 0 {
				port = parsed
			}
		}
	}
	if port <= 0 || port > 65535 {
		return "", fmt.Errorf("端口号无效: %d", port)
	}

	database, ok := config[meta.DataSourceFieldDatabase].(string)
	if !ok || strings.TrimSpace(database) == "" {
		return "", fmt.Errorf("数据库名不能为空")
	}

	username, ok := config[meta.DataSourceFieldUsername].(string)
	if !ok || strings.TrimSpace(username) == "" {
		return "", fmt.Errorf("用户名不能为空")
	}

	password, ok := config[meta.DataSourceFieldPassword].(string)
	if !ok || password == "" {
		return "", fmt.Errorf("密码不能为空")
	}

	charset := "utf8mb4"
	if cs, ok := config[meta.DataSourceFieldCharset].(string); ok && strings.TrimSpace(cs) != "" {
		charset = strings.TrimSpace(cs)
	}

	sslMode := "false"
	if rawSSL, ok := config[meta.DataSourceFieldSSLMode].(string); ok && strings.TrimSpace(rawSSL) != "" {
		switch strings.ToLower(strings.TrimSpace(rawSSL)) {
		case "disable", "false":
			sslMode = "false"
		case "require":
			sslMode = "skip-verify"
		default:
			sslMode = strings.TrimSpace(rawSSL)
		}
	}

	timeout := m.connTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	cfg := mysqlDriver.NewConfig()
	cfg.User = strings.TrimSpace(username)
	cfg.Passwd = password
	cfg.Net = "tcp"
	cfg.Addr = fmt.Sprintf("%s:%d", strings.TrimSpace(host), port)
	cfg.DBName = strings.TrimSpace(database)
	cfg.ParseTime = true
	cfg.Loc = time.Local
	cfg.AllowNativePasswords = true
	cfg.Timeout = timeout
	cfg.ReadTimeout = 120 * time.Second
	cfg.WriteTimeout = 60 * time.Second
	cfg.Params = map[string]string{
		"charset": charset,
	}
	if sslMode != "" && sslMode != "false" {
		cfg.TLSConfig = sslMode
	}

	return cfg.FormatDSN(), nil
}

// parseParamsConfig 解析参数配置
func (m *MySQLDataSource) parseParamsConfig(params map[string]interface{}) {
	if timeout, ok := params[meta.DataSourceFieldTimeout].(float64); ok && timeout > 0 {
		m.connTimeout = time.Duration(timeout) * time.Second
	}

	if maxConns, ok := params[meta.DataSourceFieldMaxConnections].(float64); ok && maxConns > 0 {
		m.maxConns = int(maxConns)
		m.maxIdleConns = m.maxConns / 10
		if m.maxIdleConns < 1 {
			m.maxIdleConns = 1
		}
	}
}

// executeSQLQuery 执行SQL查询
func (m *MySQLDataSource) executeSQLQuery(ctx context.Context, request *ExecuteRequest) (*ExecuteResponse, error) {
	startTime := time.Now()
	response := &ExecuteResponse{
		Success:   false,
		Timestamp: startTime,
		Metadata:  make(map[string]interface{}),
	}

	if request.Query == "" {
		response.Error = "SQL查询语句不能为空"
		response.Duration = time.Since(startTime)
		return response, fmt.Errorf("SQL查询语句不能为空")
	}

	// 设置查询超时（默认120s避免大表同步超时）
	queryTimeout := 120 * time.Second
	if request.Timeout > 0 {
		queryTimeout = request.Timeout
	}
	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	switch strings.ToLower(request.Operation) {
	case "query", "select", "":
		return m.executeSelectQuery(queryCtx, request.Query, response, startTime)
	case "insert", "update", "delete":
		return m.executeModifyQuery(queryCtx, request.Query, response, startTime)
	case "batch":
		return m.executeBatchQuery(queryCtx, request, response, startTime)
	default:
		response.Error = fmt.Sprintf("不支持的操作类型: %s", request.Operation)
		response.Duration = time.Since(startTime)
		return response, fmt.Errorf("不支持的操作类型: %s", request.Operation)
	}
}

// executeSelectQuery 执行查询操作
func (m *MySQLDataSource) executeSelectQuery(ctx context.Context, query string, response *ExecuteResponse, startTime time.Time) (*ExecuteResponse, error) {
	rows, err := m.db.QueryContext(ctx, query)
	if err != nil {
		response.Error = fmt.Sprintf("执行MySQL查询失败: %v", err)
		response.Duration = time.Since(startTime)
		return response, err
	}
	defer rows.Close()

	columns, err := rows.Columns()
	if err != nil {
		response.Error = fmt.Sprintf("获取列信息失败: %v", err)
		response.Duration = time.Since(startTime)
		return response, err
	}

	var results []map[string]interface{}
	for rows.Next() {
		values := make([]interface{}, len(columns))
		valuePtrs := make([]interface{}, len(columns))
		for i := range values {
			valuePtrs[i] = &values[i]
		}

		if err := rows.Scan(valuePtrs...); err != nil {
			response.Error = fmt.Sprintf("扫描行数据失败: %v", err)
			response.Duration = time.Since(startTime)
			return response, err
		}

		row := make(map[string]interface{}, len(columns))
		for i, col := range columns {
			val := values[i]
			if b, ok := val.([]byte); ok {
				row[col] = string(b)
			} else {
				row[col] = val
			}
		}
		results = append(results, row)
	}

	if err := rows.Err(); err != nil {
		response.Error = fmt.Sprintf("读取MySQL数据时发生错误: %v", err)
		response.Duration = time.Since(startTime)
		return response, err
	}

	response.Success = true
	response.Data = results
	response.RowCount = int64(len(results))
	response.Duration = time.Since(startTime)
	response.Metadata["columns"] = columns
	response.Metadata["row_count"] = len(results)
	response.Metadata["query"] = query

	return response, nil
}

// executeModifyQuery 执行修改操作
func (m *MySQLDataSource) executeModifyQuery(ctx context.Context, query string, response *ExecuteResponse, startTime time.Time) (*ExecuteResponse, error) {
	result, err := m.db.ExecContext(ctx, query)
	if err != nil {
		response.Error = fmt.Sprintf("执行MySQL修改操作失败: %v", err)
		response.Duration = time.Since(startTime)
		return response, err
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		response.Error = fmt.Sprintf("获取影响行数失败: %v", err)
		response.Duration = time.Since(startTime)
		return response, err
	}

	response.Success = true
	response.RowCount = rowsAffected
	response.Duration = time.Since(startTime)
	response.Metadata["query"] = query
	response.Message = fmt.Sprintf("成功执行，影响 %d 行", rowsAffected)

	return response, nil
}

// executeBatchQuery 执行批量操作
func (m *MySQLDataSource) executeBatchQuery(ctx context.Context, request *ExecuteRequest, response *ExecuteResponse, startTime time.Time) (*ExecuteResponse, error) {
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		response.Error = fmt.Sprintf("开始事务失败: %v", err)
		response.Duration = time.Since(startTime)
		return response, err
	}
	defer tx.Rollback()

	var totalRowsAffected int64
	queries, ok := request.Data.([]interface{})
	if !ok {
		response.Error = "批量操作数据格式错误"
		response.Duration = time.Since(startTime)
		return response, fmt.Errorf("批量操作数据格式错误")
	}

	for i, queryData := range queries {
		queryStr, ok := queryData.(string)
		if !ok {
			response.Error = fmt.Sprintf("第 %d 个查询格式错误", i+1)
			response.Duration = time.Since(startTime)
			return response, fmt.Errorf("第 %d 个查询格式错误", i+1)
		}

		result, err := tx.ExecContext(ctx, queryStr)
		if err != nil {
			response.Error = fmt.Sprintf("执行第 %d 个查询失败: %v", i+1, err)
			response.Duration = time.Since(startTime)
			return response, err
		}

		rowsAffected, _ := result.RowsAffected()
		totalRowsAffected += rowsAffected
	}

	if err := tx.Commit(); err != nil {
		response.Error = fmt.Sprintf("提交事务失败: %v", err)
		response.Duration = time.Since(startTime)
		return response, err
	}

	response.Success = true
	response.RowCount = totalRowsAffected
	response.Duration = time.Since(startTime)
	response.Message = fmt.Sprintf("批量操作成功，共影响 %d 行", totalRowsAffected)
	response.Metadata["batch_size"] = len(queries)

	return response, nil
}
