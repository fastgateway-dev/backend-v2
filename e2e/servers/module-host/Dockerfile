# Builds two versions of a small Envoy dynamic module and serves them over plain
# HTTP inside the cluster.
#
# They are built against the header of Envoy v1.38, the oldest version Envoy
# Gateway loads modules from a URL with. Later versions load them too.
#
# The checksums are computed here and read out of the image by CI, as for
# wasm-host: they depend on the compiler and the CPU type.
FROM debian:12-slim AS build
RUN apt-get update && apt-get install -y --no-install-recommends gcc libc6-dev
WORKDIR /src
ADD --checksum=sha256:5c54bfc141a7cc45974781ce9bb3bc291f6911aced7970a96009e19ba95ab445 \
    https://raw.githubusercontent.com/envoyproxy/envoy/v1.38.4/source/extensions/dynamic_modules/abi/abi.h ./
COPY module.c ./
RUN mkdir /out && for v in v1 v2; do \
      gcc -shared -fPIC -O2 -s -DVERSION="\"$v\"" -o "/out/$v.so" module.c || exit 1; \
      sha256sum "/out/$v.so" | cut -d' ' -f1 > "/out/$v.so.sha256"; \
    done

FROM nginx:1.25-alpine
COPY --from=build /out/ /usr/share/nginx/html/
