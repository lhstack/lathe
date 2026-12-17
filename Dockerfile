FROM alpine:3.23.5
LABEL author="lhstack@foxmail.com"
ENV TZ="Asia/Shanghai" \
    LANG="C.UTF-8" \
    UV_CACHE_DIR="/cache/uv" \
    UV_TOOL_DIR="/cache/uv-tools" \
    UV_TOOL_BIN_DIR="/cache/bin" \
    NPM_CONFIG_CACHE="/cache/npm" \
    NPM_CONFIG_PREFIX="/cache/npm-global" \
    PATH="/cache/bin:/cache/npm-global/bin:/usr/local/bin:/root/.local/bin:${PATH}"
RUN sed -i 's/dl-cdn.alpinelinux.org/mirrors.aliyun.com/g' /etc/apk/repositories \
        && apk update \
        && apk add --no-cache \
            ca-certificates \
            curl \
            fontconfig \
            git \
            nodejs \
            npm \
            tini \
            ttf-dejavu \
            tzdata \
        && ln -snf /usr/share/zoneinfo/Asia/Shanghai /etc/localtime \
        && echo "$TZ" > /etc/timezone \
        && curl -LsSf https://astral.sh/uv/install.sh | sh \
        && install -m 755 /root/.local/bin/uv /usr/local/bin/uv \
        && mkdir -p /cache/uv /cache/uv-tools /cache/npm /cache/npm-global /cache/bin \
        && git --version \
        && node --version \
        && npm --version \
        && uv --version
ENTRYPOINT ["tini"]

## docker build --network host -t alpine:3.23.5-tini .