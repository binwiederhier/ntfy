# Alpine does not support adding "tzdata" on ARM anymore, so only the amd64 image has it, see
# https://github.com/binwiederhier/ntfy/issues/894
FROM alpine AS base-amd64
RUN apk add --no-cache tzdata

FROM alpine AS base-arm64

FROM alpine AS base-arm

FROM base-$TARGETARCH

ARG TARGETPLATFORM
ARG VERSION=dev

LABEL org.opencontainers.image.authors="philipp.heckel@gmail.com"
LABEL org.opencontainers.image.url="https://ntfy.sh/"
LABEL org.opencontainers.image.documentation="https://docs.ntfy.sh/"
LABEL org.opencontainers.image.source="https://github.com/binwiederhier/ntfy"
LABEL org.opencontainers.image.vendor="Philipp C. Heckel"
LABEL org.opencontainers.image.licenses="Apache-2.0, GPL-2.0"
LABEL org.opencontainers.image.title="ntfy"
LABEL org.opencontainers.image.description="Send push notifications to your phone or desktop using PUT/POST"
LABEL org.opencontainers.image.version="$VERSION"

COPY $TARGETPLATFORM/ntfy /usr/bin

EXPOSE 80/tcp
ENTRYPOINT ["ntfy"]
