package model

import (
	"context"
	"fmt"
	"reflect"

	"gorm.io/gorm/schema"
)

// nullableUUIDSerializer UUID 列 ↔ string 字段的双向适配（GORM serializer）：
// 空串写 NULL（0027/0057 历史列以 '' 为「未登记」哨兵，0078 升级为原生 uuid 后
// 该语义由 NULL 承接），NULL 读回空串——业务代码仍以 string 比较，零改动。
// 使用方：takeover_items.application_id / environment_id
type nullableUUIDSerializer struct{}

func (nullableUUIDSerializer) Scan(ctx context.Context, field *schema.Field, dst reflect.Value, dbValue interface{}) error {
	if dbValue == nil {
		return field.Set(ctx, dst, "")
	}
	var s string
	switch v := dbValue.(type) {
	case string:
		s = v
	case []byte:
		s = string(v)
	default:
		return fmt.Errorf("nullableuuid: 不支持的数据库值类型 %T", dbValue)
	}
	return field.Set(ctx, dst, s)
}

func (nullableUUIDSerializer) Value(_ context.Context, _ *schema.Field, _ reflect.Value, fieldValue interface{}) (interface{}, error) {
	if s, ok := fieldValue.(string); ok && s == "" {
		return nil, nil
	}
	return fieldValue, nil
}

func init() {
	schema.RegisterSerializer("nullableuuid", nullableUUIDSerializer{})
}
