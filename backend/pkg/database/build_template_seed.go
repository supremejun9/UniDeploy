package database

import (
	"errors"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

// 内置 seed 模板正文：固化已验证的构建实践——多阶段、RUNTIME_ARG 全局声明
// （FROM 仅消费全局 ARG）、Maven/缓存挂载、运行时参数 ARG 注入。
// 参数经 build-arg 覆盖，模板保存时可升级出 v2+
const (
	seedTemplateJavaSpringboot = `# 平台托管模板 java-springboot：Spring Boot 单模块 jar
ARG SERVER_PORT
ARG JAVA_OPTS
ARG BUILD_BASE_IMAGE
ARG RUNTIME_BASE_IMAGE
FROM ${BUILD_BASE_IMAGE} AS build
WORKDIR /workspace
COPY pom.xml .
RUN --mount=type=cache,target=/root/.m2 mvn -f pom.xml -B -U -Dmaven.test.skip=true dependency:go-offline
COPY src ./src
RUN --mount=type=cache,target=/root/.m2 mvn -f pom.xml -B -U -Dmaven.test.skip=true clean package \
    && mkdir -p /app \
    && cp target/*.jar /app/app.jar

FROM ${RUNTIME_BASE_IMAGE}
ARG SERVER_PORT=8080
ARG JAVA_OPTS=""
ENV SERVER_PORT=${SERVER_PORT} JAVA_OPTS=${JAVA_OPTS}
COPY --from=build /app/app.jar /app/app.jar
EXPOSE ${SERVER_PORT}
ENTRYPOINT ["sh", "-c", "exec java $JAVA_OPTS -jar /app/app.jar"]`

	seedTemplateJavaMultiModule = `# 平台托管模板 java-multi-module：Maven 多模块（构建命令参数化）
ARG BUILD_COMMAND
ARG SERVER_PORT
ARG JAVA_OPTS
ARG BUILD_BASE_IMAGE
ARG RUNTIME_BASE_IMAGE
FROM ${BUILD_BASE_IMAGE} AS build
WORKDIR /workspace
COPY pom.xml .
RUN --mount=type=cache,target=/root/.m2 mvn -f pom.xml -B -U -Dmaven.test.skip=true dependency:go-offline
COPY . .
RUN --mount=type=cache,target=/root/.m2 sh -c "${BUILD_COMMAND}"

FROM ${RUNTIME_BASE_IMAGE}
ARG SERVER_PORT=8080
ARG JAVA_OPTS=""
ENV SERVER_PORT=${SERVER_PORT} JAVA_OPTS=${JAVA_OPTS}
COPY --from=build /app/app.jar /app/app.jar
EXPOSE ${SERVER_PORT}
ENTRYPOINT ["sh", "-c", "exec java $JAVA_OPTS -jar /app/app.jar"]`

	seedTemplateJavaWar = `# 平台托管模板 java-war：WAR 包部署到 Servlet 容器
ARG BUILD_COMMAND
ARG BUILD_BASE_IMAGE
ARG RUNTIME_BASE_IMAGE
FROM ${BUILD_BASE_IMAGE} AS build
WORKDIR /workspace
COPY pom.xml .
RUN --mount=type=cache,target=/root/.m2 mvn -f pom.xml -B -U -Dmaven.test.skip=true dependency:go-offline
COPY . .
RUN --mount=type=cache,target=/root/.m2 sh -c "${BUILD_COMMAND}"

FROM ${RUNTIME_BASE_IMAGE}
COPY --from=build /app/app.war /usr/local/tomcat/webapps/ROOT.war
EXPOSE 8080`

	seedTemplateNodeFrontend = `# 平台托管模板 node-frontend：Node 构建产物由 Nginx 托管
ARG BUILD_COMMAND
ARG OUTPUT_DIR
ARG BUILD_BASE_IMAGE
ARG RUNTIME_BASE_IMAGE
FROM ${BUILD_BASE_IMAGE} AS build
WORKDIR /workspace
COPY package.json package-lock.json* ./
RUN --mount=type=cache,target=/root/.npm npm ci || npm install
COPY . .
RUN sh -c "${BUILD_COMMAND}"

FROM ${RUNTIME_BASE_IMAGE}
ARG OUTPUT_DIR=dist
COPY --from=build /workspace/${OUTPUT_DIR} /usr/share/nginx/html
EXPOSE 80`

	seedTemplateJavaMavenCustomJar = `ARG BUILD_BASE_IMAGE
ARG RUNTIME_BASE_IMAGE

FROM ${BUILD_BASE_IMAGE} AS builder
ARG MAVEN_CMD="mvn clean package -Dmaven.test.skip=true -U"
WORKDIR /workspace
COPY . .
RUN sh -c "${MAVEN_CMD}"

FROM ${RUNTIME_BASE_IMAGE}
USER root

ENV JAVA_OPTS="-Xms512m -Xmx1024m"
ENV JVM_TUNING="-XX:+UseG1GC -XX:-OmitStackTraceInFastThrow"
ENV SPRING_OPTS="-Djava.security.egd=file:/dev/./urandom"

RUN addgroup -g 10000 appgroup && \
    adduser -u 10000 -G appgroup -D -s /sbin/nologin appuser

WORKDIR /app
ARG MODULE_PATH=target
ARG JAR_NAME=app
COPY --from=builder /workspace/${MODULE_PATH}/${JAR_NAME}.jar /app/app.jar
RUN chown -R appuser:appgroup /app

USER appuser
EXPOSE 8080/tcp
ENTRYPOINT ["sh", "-c", "exec java $JAVA_OPTS $JVM_TUNING $SPRING_OPTS -jar /app/app.jar"]`
)

// builtinBuildTemplates 内置模板清单（seed 与一致性测试共用）
func builtinBuildTemplates() []model.BuildTemplate {
	return []model.BuildTemplate{
		{
			Name:     "java-springboot",
			Category: "java-springboot",
			Content:  seedTemplateJavaSpringboot,
			ParamsSchema: []model.BuildTemplateParam{
				{Name: "SERVER_PORT", Description: "应用监听端口", Default: "8080"},
				{Name: "JAVA_OPTS", Description: "JVM 启动参数，如 -Xms512m -Xmx2g"},
			},
			IsBuiltin: true,
			Remarks:   "内置：Spring Boot 单模块 jar（Maven 缓存 + 双基础镜像）",
		},
		{
			Name:     "java-multi-module",
			Category: "java-multi-module",
			Content:  seedTemplateJavaMultiModule,
			ParamsSchema: []model.BuildTemplateParam{
				{Name: "BUILD_COMMAND", Description: "Maven 构建命令，须把启动 jar 复制到 /app/app.jar，如 mvn -B -Dmaven.test.skip=true -pl web -am package && cp web/target/*.jar /app/app.jar", Required: true},
				{Name: "SERVER_PORT", Description: "应用监听端口", Default: "8080"},
				{Name: "JAVA_OPTS", Description: "JVM 启动参数"},
			},
			IsBuiltin: true,
			Remarks:   "内置：Maven 多模块（构建命令参数化）",
		},
		{
			Name:     "java-war",
			Category: "java-war",
			Content:  seedTemplateJavaWar,
			ParamsSchema: []model.BuildTemplateParam{
				{Name: "BUILD_COMMAND", Description: "Maven 构建命令，须把 WAR 复制到 /app/app.war，如 mvn -B -Dmaven.test.skip=true package && cp target/*.war /app/app.war", Required: true},
			},
			IsBuiltin: true,
			Remarks:   "内置：WAR 部署到 Servlet 容器（运行镜像为 Tomcat）",
		},
		{
			Name:     "node-frontend",
			Category: "node-frontend",
			Content:  seedTemplateNodeFrontend,
			ParamsSchema: []model.BuildTemplateParam{
				{Name: "BUILD_COMMAND", Description: "前端构建命令，如 npm run build", Required: true},
				{Name: "OUTPUT_DIR", Description: "构建产物目录（相对仓库根）", Default: "dist"},
			},
			IsBuiltin: true,
			Remarks:   "内置：前端产物由 Nginx 托管",
		},
		{
			Name:     "Java Maven 多阶段构建（自定义 JAR）",
			Category: "java",
			Content:  seedTemplateJavaMavenCustomJar,
			ParamsSchema: []model.BuildTemplateParam{
				{
					Name:        "MODULE_PATH",
					Description: "Maven 产物目录（多模块填如 hongkong-finance-business/target，单模块默认 target）",
					Default:     "target",
					Required:    false,
				},
				{
					Name:        "JAR_NAME",
					Description: "产物 JAR 文件名（不含 .jar 后缀，如 hongkong-finance-business-1.0.0-SNAPSHOT）",
					Default:     "app",
					Required:    true,
				},
				{
					Name:        "MAVEN_CMD",
					Description: "Maven 编译打包命令",
					Default:     "mvn clean package -Dmaven.test.skip=true -U",
					Required:    false,
				},
			},
			IsBuiltin: true,
			Remarks:   "Maven 编译镜像 + Alpine JDK 运行镜像两阶段构建，非 root appuser(10000) 运行，支持按环境环境变量覆盖 JAVA_OPTS / SPRING_OPTS",
			CreatedBy: "system",
		},
	}
}

// SeedBuildTemplates 启动时写入/回填内置构建模板（按名 First-OrCreate，
// 不覆盖既有内容——用户改动后以库内版本为准）。IsBuiltin=true 不可删除。
// 同时补齐当前版本的不可变快照（版本历史表 build_template_versions，幂等）
func SeedBuildTemplates(db *gorm.DB) error {
	seed := builtinBuildTemplates()
	for i := range seed {
		tmpl := seed[i]
		var existing model.BuildTemplate
		err := db.Where("name = ?", tmpl.Name).First(&existing).Error
		if err == nil {
			if err := ensureBuildTemplateVersionSnapshot(db, &existing); err != nil {
				return err
			}
			continue
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&tmpl).Error; err != nil {
				return err
			}
			return ensureBuildTemplateVersionSnapshot(tx, &tmpl)
		}); err != nil {
			return err
		}
	}
	return nil
}

// ensureBuildTemplateVersionSnapshot 当前版本快照缺失时补一行（幂等）
func ensureBuildTemplateVersionSnapshot(db *gorm.DB, tmpl *model.BuildTemplate) error {
	var n int64
	if err := db.Model(&model.BuildTemplateVersion{}).
		Where("template_id = ? AND version = ?", tmpl.ID, tmpl.Version).
		Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	return db.Create(&model.BuildTemplateVersion{
		TemplateID:   tmpl.ID,
		Version:      tmpl.Version,
		ParamsSchema: tmpl.ParamsSchema,
		Content:      tmpl.Content,
		Remarks:      tmpl.Remarks,
		CreatedBy:    tmpl.CreatedBy,
	}).Error
}
