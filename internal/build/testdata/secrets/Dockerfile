# What the build secrets integration test builds, from this repository at the
# commit under test: steps that read a secret and record what they got, so the
# test can check it and then look for the secret in what came out.
FROM busybox:1.37
ARG PLAIN_VALUE
# Nothing about this step changes with a variable's value, so it runs again
# only when the build's cache key changes.
RUN head -c 16 /dev/urandom | od -An -tx1 > /stamp
RUN printf '%s' "$PLAIN_VALUE" > /plain
# The token as an environment variable. Its hash goes into the image; the
# token goes into the log, which the agent masks.
RUN --mount=type=secret,id=BUILD_TOKEN,env=BUILD_TOKEN,required=true \
    printf '%s' "$BUILD_TOKEN" | sha256sum | cut -d' ' -f1 > /token.sha256 && echo "token is $BUILD_TOKEN"
# And as a file, which is where a step finds it without env=.
RUN --mount=type=secret,id=BUILD_TOKEN,required=true \
    sha256sum /run/secrets/BUILD_TOKEN | cut -d' ' -f1 > /file.sha256
