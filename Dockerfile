FROM scratch
ARG TARGETARCH
COPY dist/operator-linux-${TARGETARCH} /operator
COPY dist/borelace-linux-${TARGETARCH} /borelace
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/operator"]
