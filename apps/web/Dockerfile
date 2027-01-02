# syntax=docker/dockerfile:1
FROM node:24.22.3-bookworm-slim@sha256:873f586f3794f52281bd039bf02c048a0be08fde619338f9941bad1eb6b34530 AS build
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci
COPY . .
ARG VITE_PUBLIC_CATALOG_ONLY=false
ARG VITE_PUBLIC_COMMUNITY=false
RUN npm run build && if [ "$VITE_PUBLIC_CATALOG_ONLY" = "true" ]; then \
  rm -r dist/design/hero dist/design/themes dist/design/brand; \
  sed -i '/rel="icon"/d' dist/index.html; \
fi

FROM nginx:1.30.8-alpine@sha256:8eb04fe3b385090e9aa02961f77398ad09b6bf33ab07f6669a5bb7acce22c0d3 AS serve
ENV WEB_API_UPSTREAM=backend:8080
ENV NGINX_ENVSUBST_FILTER=^WEB_API_UPSTREAM$
COPY nginx/default.conf.template /etc/nginx/templates/default.conf.template
COPY --from=build /app/dist /usr/share/nginx/html
EXPOSE 8080
