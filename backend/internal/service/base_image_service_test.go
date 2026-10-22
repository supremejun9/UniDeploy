package service

import (
	"testing"
)

func TestValidateBaseImageInput(t *testing.T) {
	tests := []struct {
		name    string
		input   SaveBaseImageInput
		wantErr bool
	}{
		{
			name:    "合法镜像引用",
			input:   SaveBaseImageInput{Name: "jdk21-native", ImageRef: "harbor.example.com/base/jdk:21"},
			wantErr: false,
		},
		{
			name:    "官方短引用合法",
			input:   SaveBaseImageInput{Name: "jdk17", ImageRef: "eclipse-temurin:17-jre"},
			wantErr: false,
		},
		{
			name:    "名称为空",
			input:   SaveBaseImageInput{Name: "", ImageRef: "harbor.example.com/base/jdk:21"},
			wantErr: true,
		},
		{
			name:    "镜像地址为空",
			input:   SaveBaseImageInput{Name: "jdk21", ImageRef: ""},
			wantErr: true,
		},
		{
			name:    "镜像地址含空白",
			input:   SaveBaseImageInput{Name: "jdk21", ImageRef: "harbor.example.com/base/jdk:21 extra"},
			wantErr: true,
		},
		{
			name:    "镜像地址含引号",
			input:   SaveBaseImageInput{Name: "jdk21", ImageRef: `harbor.example.com/base/"jdk":21`},
			wantErr: true,
		},
		{
			name:    "镜像地址首尾空白",
			input:   SaveBaseImageInput{Name: "jdk21", ImageRef: " harbor.example.com/base/jdk:21 "},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateBaseImageInput(tt.input)
			if (err != nil) != tt.wantErr {
				t.Fatalf("wantErr=%v, got=%v", tt.wantErr, err)
			}
		})
	}
}
