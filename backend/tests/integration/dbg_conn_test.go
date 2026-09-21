package integration

import (
	"fmt"
	"os"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func TestDbgOpenFreshReplica(t *testing.T) {
	baseDSN := os.Getenv("TEST_DB_URL")
	if baseDSN == "" {
		baseDSN = "host=127.0.0.1 port=5432 user=unideploy password=unid*ploy dbname=test_db sslmode=disable TimeZone=UTC"
	}
	admin, err := gorm.Open(postgres.Open(baseDSN), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		fmt.Printf("REPLICA FAIL: %v\n", err)
		return
	}
	adminDB, _ := admin.DB()
	adminDB.Close()
	fmt.Println("REPLICA OK")
}
