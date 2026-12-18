FROM scratch
ARG TARGETARCH
COPY dist/operator-linux-${TARGETARCH} /operator
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/operator"]
