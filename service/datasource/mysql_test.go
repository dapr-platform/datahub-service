package datasource

import (
	"context"
	"strings"
	"testing"

	"datahub-service/service/meta"
	"datahub-service/service/models"

	mysqlDriver "github.com/go-sql-driver/mysql"
)

func TestMySQLMetadataAndValidation(t *testing.T) {
	def, exists := meta.DataSourceTypes[meta.DataSourceTypeDBMySQL]
	if !exists {
		t.Fatalf("expected %s to be registered in meta.DataSourceTypes", meta.DataSourceTypeDBMySQL)
	}
	if def.Category != meta.DataSourceCategoryDatabase {
		t.Fatalf("expected category database, got %s", def.Category)
	}

	res := def.ValidateConfig(
		map[string]interface{}{
			meta.DataSourceFieldHost:     "113.249.117.96",
			meta.DataSourceFieldPort:     float64(13306),
			meta.DataSourceFieldDatabase: "univ",
			meta.DataSourceFieldUsername: "root",
			meta.DataSourceFieldPassword: "Haha@2025",
			meta.DataSourceFieldCharset:  "utf8mb4",
			meta.DataSourceFieldSSLMode:  "false",
		},
		map[string]interface{}{
			meta.DataSourceFieldTimeout:        float64(30),
			meta.DataSourceFieldMaxConnections: float64(50),
		},
	)
	if !res.IsValid {
		t.Fatalf("expected config to be valid, got errors: %v", res.Errors)
	}
}

func TestMySQLBuildDSN_SpecialCharacters(t *testing.T) {
	ds := NewMySQLDataSource().(*MySQLDataSource)
	dsn, err := ds.buildDSN(map[string]interface{}{
		meta.DataSourceFieldHost:     "113.249.117.96",
		meta.DataSourceFieldPort:     float64(13306),
		meta.DataSourceFieldDatabase: "univ",
		meta.DataSourceFieldUsername: "root",
		meta.DataSourceFieldPassword: "Haha@2025",
		meta.DataSourceFieldCharset:  "utf8mb4",
		meta.DataSourceFieldSSLMode:  "false",
	})
	if err != nil {
		t.Fatalf("buildDSN failed: %v", err)
	}

	parsed, err := mysqlDriver.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("ParseDSN failed for %q: %v", dsn, err)
	}
	if parsed.Passwd != "Haha@2025" {
		t.Fatalf("expected password Haha@2025, got %q", parsed.Passwd)
	}
	if parsed.Addr != "113.249.117.96:13306" {
		t.Fatalf("expected addr 113.249.117.96:13306, got %q", parsed.Addr)
	}
	if parsed.DBName != "univ" {
		t.Fatalf("expected db univ, got %q", parsed.DBName)
	}
	if !parsed.ParseTime {
		t.Fatalf("expected ParseTime=true")
	}
}

func TestMySQLRegistryAndTestInstance(t *testing.T) {
	registry := NewDataSourceRegistry()
	instance, err := registry.CreateDataSource(meta.DataSourceTypeDBMySQL)
	if err != nil {
		t.Fatalf("CreateDataSource failed: %v", err)
	}
	mysqlDS, ok := instance.(*MySQLDataSource)
	if !ok {
		t.Fatalf("expected *MySQLDataSource, got %T", instance)
	}
	if !mysqlDS.IsResident() {
		t.Fatalf("expected normal MySQL instance to be resident")
	}

	mgr := NewDefaultDataSourceManager(registry.factory)
	testInst, err := mgr.CreateTestInstance(meta.DataSourceTypeDBMySQL)
	if err != nil {
		t.Fatalf("CreateTestInstance failed: %v", err)
	}
	if testInst.IsResident() {
		t.Fatalf("expected test MySQL instance to be non-resident")
	}

	err = testInst.Init(context.Background(), &models.DataSource{
		ID:       "test-mysql",
		Type:     meta.DataSourceTypeDBMySQL,
		Category: meta.DataSourceCategoryDatabase,
		ConnectionConfig: models.JSONB{
			meta.DataSourceFieldHost:     "127.0.0.1",
			meta.DataSourceFieldPort:     float64(3306),
			meta.DataSourceFieldDatabase: "univ",
			meta.DataSourceFieldUsername: "root",
			meta.DataSourceFieldPassword: "Haha@2025",
		},
	})
	if err != nil {
		t.Fatalf("testInst.Init failed: %v", err)
	}
}

func TestMySQLQueryBuilder(t *testing.T) {
	ds := &models.DataSource{
		ID:       "ds-mysql",
		Type:     meta.DataSourceTypeDBMySQL,
		Category: meta.DataSourceCategoryDatabase,
	}
	iface := &models.DataInterface{
		ID: "if-log",
		InterfaceConfig: models.JSONB{
			meta.DataSourceFieldSchema:             "public",
			meta.DataInterfaceConfigFieldTableName: "iot_device_log_0",
		},
	}

	qb, err := NewQueryBuilder(ds, iface)
	if err != nil {
		t.Fatalf("NewQueryBuilder failed: %v", err)
	}

	fullReq, err := qb.BuildSyncRequestWithPagination("full", nil, map[string]interface{}{
		"page":      2,
		"page_size": 100,
	})
	if err != nil {
		t.Fatalf("BuildSyncRequestWithPagination failed: %v", err)
	}
	expectedFull := "SELECT * FROM `iot_device_log_0` LIMIT 100 OFFSET 100"
	if fullReq.Query != expectedFull {
		t.Fatalf("expected %q, got %q", expectedFull, fullReq.Query)
	}

	incReq, err := qb.BuildIncrementalRequest(&IncrementalParams{
		LastSyncValue:  uint64(123456),
		IncrementalKey: "id",
		ComparisonType: "gt",
		BatchSize:      500,
	})
	if err != nil {
		t.Fatalf("BuildIncrementalRequest failed: %v", err)
	}
	expectedInc := "SELECT * FROM `iot_device_log_0` WHERE `id` > 123456 ORDER BY `id` ASC LIMIT 500"
	if incReq.Query != expectedInc {
		t.Fatalf("expected %q, got %q", expectedInc, incReq.Query)
	}

	testReq, err := qb.BuildTestRequest(map[string]interface{}{"limit": 5})
	if err != nil {
		t.Fatalf("BuildTestRequest failed: %v", err)
	}
	if !strings.Contains(testReq.Query, "`iot_device_log_0` LIMIT 5") {
		t.Fatalf("unexpected test query: %q", testReq.Query)
	}
}
