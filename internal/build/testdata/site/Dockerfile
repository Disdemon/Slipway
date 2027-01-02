# A small site that the BuildKit integration test builds from this
# repository, at the commit under test.
FROM busybox:1.37
COPY index.html /www/index.html
RUN test "$(cat /www/index.html)" = "built by dokforge"
CMD ["httpd", "-f", "-p", "8080", "-h", "/www"]
