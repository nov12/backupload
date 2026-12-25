# syntax=docker/dockerfile:1
# 容器镜像（web UI 版本），由 ci.yml 在发布时构建并推送到 ghcr.io。本地构建：docker build -t backupload .
# 说明见 docs/docker.md。

# 在构建机本身的架构上交叉编译，多架构构建不需要 QEMU；最终镜像里也没有 RUN
FROM --platform=$BUILDPLATFORM golang:alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH TARGETVARIANT
# 发布时传入版本号；为空时用代码中的版本号
ARG VERSION=
RUN if [ "$TARGETARCH" = arm ]; then export GOARM="${TARGETVARIANT#v}"; fi; \
    CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" go build -tags webui -trimpath \
      -ldflags "-s -w ${VERSION:+-X github.com/nov12/backupload/internal/cli.version=$VERSION}" \
      -o /out/backupload .

# alpine 自带 CA 证书；时区数据内置在程序中
FROM alpine:3
COPY --from=build /out/backupload /usr/local/bin/backupload
COPY LICENSE /usr/share/licenses/backupload/LICENSE
# 告诉程序自己运行在镜像中：不做在线升级，Web 界面默认监听 0.0.0.0
ENV BACKUPLOAD_CONTAINER=1
# 默认读取 ./config.toml，相对路径（data/、output/）也相对于这里
WORKDIR /config
EXPOSE 8080
ENTRYPOINT ["backupload"]
CMD ["daemon"]
