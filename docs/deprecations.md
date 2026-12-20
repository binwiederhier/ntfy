# Deprecations and breaking changes
This page is used to list deprecation notices for ntfy. Deprecated commands and options will be 
**removed after 1-3 months** from the time they were deprecated. How long the feature is deprecated
before the behavior is changed depends on the severity of the change, and how prominent the feature is.

## Active deprecations

### ntfy server: `experimental-cluster-*` options renamed to `cluster-*`
> Active since 2026-12-20, the old names will be removed in a future release (no earlier than v2.42.0)

The [cluster options](config.md#clustering-experimental) lost their `experimental-` prefix with v2.39.0. The old names
still work on the command line, in `server.yml` and as environment variables, but will be removed in a future release.
Please rename them, e.g. `experimental-cluster-listen` to `cluster-listen` and `NTFY_EXPERIMENTAL_CLUSTER_LISTEN`
to `NTFY_CLUSTER_LISTEN`. This applies to `cluster-node-id`, `cluster-listen`, `cluster-advertise-url`,
`cluster-secret`, `cluster-role`, `cluster-batch-linger`, `cluster-drain-delay` and `cluster-drain-duration`.

=== "Before"
    ```yaml
    experimental-cluster-node-id: "node-1"
    experimental-cluster-listen: "10.0.0.5:2587"
    experimental-cluster-secret: "long-random-shared-secret"
    ```

=== "After"
    ```yaml
    cluster-node-id: "node-1"
    cluster-listen: "10.0.0.5:2587"
    cluster-secret: "long-random-shared-secret"
    ```

## Previous deprecations

### ntfy CLI: `ntfy publish --env-topic` will be removed
> Active since 2022-06-20, behavior changed with v1.30.1

The `ntfy publish --env-topic` option will be removed. It'll still be possible to specify a topic via the
`NTFY_TOPIC` environment variable, but it won't be necessary anymore to specify the `--env-topic` flag.

=== "Before"
    ```
    $ NTFY_TOPIC=mytopic ntfy publish --env-topic "this is the message"
    ```

=== "After"
    ```
    $ NTFY_TOPIC=mytopic ntfy publish "this is the message"
    ```

### <del>Android app: WebSockets will become the default connection protocol</del>
> Active since 2022-03-13, behavior will not change (deprecation removed 2022-06-20)

Instant delivery connections and connections to self-hosted servers in the Android app were going to switch
to use the WebSockets protocol by default. It was decided to keep JSON stream as the most compatible default
and add a notice banner in the Android app instead.

### Android app: Using `since=<timestamp>` instead of `since=<id>`
> Active since 2022-02-27, behavior changed with v1.14.0

The Android app started using `since=<id>` instead of `since=<timestamp>`, which means as of Android app v1.14.0, 
it will not work with servers older than v1.16.0 anymore. This is to simplify handling of deduplication in the Android app.

The `since=<timestamp>` endpoint will continue to work. This is merely a notice that the Android app behavior will change.

### Running server via `ntfy` (instead of `ntfy serve`)
> Deprecated 2021-12-17, behavior changed with v1.10.0

As more commands are added to the `ntfy` CLI tool, using just `ntfy` to run the server is not practical
anymore. Please use `ntfy serve` instead. This also applies to Docker images, as they can also execute more than
just the server.

=== "Before"
    ```
    $ ntfy
    2021/12/17 08:16:01 Listening on :80/http
    ```

=== "After"
    ```
    $ ntfy serve
    2021/12/17 08:16:01 Listening on :80/http
    ```

