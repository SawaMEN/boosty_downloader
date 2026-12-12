# Standalone error pages for a reverse proxy

These three self-contained HTML files match the application theme and do not
depend on the application or its CSS being available. The application itself
renders 500/502/503 for document responses when it is running; a gateway must
serve its own error page when the backend cannot be reached.

For a separate Nginx deployment, copy the HTML files to a directory readable
by Nginx, e.g. /var/www/boosty-errors. In the existing server configuration,
apply the following directives only to the browser root location (merge
them with the existing proxy settings; do not replace the TLS configuration).

```nginx
# Inside the existing server block:
location = / {
    proxy_pass http://127.0.0.1:8443;
    # Keep the existing proxy headers and TLS-related settings.
    proxy_intercept_errors on;
    error_page 500 /__boosty_error/500.html;
    error_page 502 /__boosty_error/502.html;
    error_page 503 /__boosty_error/503.html;
}
location ^~ /__boosty_error/ {
    internal;
    alias /var/www/boosty-errors/;
    add_header Cache-Control "no-store" always;
    add_header X-Content-Type-Options "nosniff" always;
    add_header X-Frame-Options "DENY" always;
    add_header Content-Security-Policy "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'" always;
}
```

The example assumes an HTTP upstream on port 8443; use the actual upstream
address and scheme. Keep API, library/media and asset locations outside the
root error interception, preserving their ordinary status and payload. The
original error status is retained because error_page has no =200 override.
Test with nginx -t before reloading. The native and Docker installers do not
modify a separately managed reverse proxy.

The PWA root offline fallback uses the same visual language, without caching
private data or depending on external stylesheets.
