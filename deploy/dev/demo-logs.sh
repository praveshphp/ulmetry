#!/usr/bin/env bash
# Writes realistic demo logs to /tmp/ulmetry-demo for local testing of log
# shipping: an Nginx-style access log, a PHP error log with stack traces,
# and JSON app logs. Runs until Ctrl+C (or for $1 seconds).
set -euo pipefail
dir=/tmp/ulmetry-demo
mkdir -p "$dir"
end=$(( $(date +%s) + ${1:-86400} ))
paths=(/ /shop /product/12 /product/7 /cart /checkout /wp-login.php /api/orders)
statuses=(200 200 200 200 200 304 301 404 500 502)
i=0
echo "writing demo logs to $dir (Ctrl+C to stop)"
while [ "$(date +%s)" -lt "$end" ]; do
  i=$((i + 1))
  p=${paths[$((RANDOM % ${#paths[@]}))]}
  s=${statuses[$((RANDOM % ${#statuses[@]}))]}
  rt="0.$(printf '%03d' $((RANDOM % 900)))"
  printf '203.0.113.%d - - [%s] "GET %s HTTP/1.1" %s %d "-" "Mozilla/5.0" %s\n' \
    $((RANDOM % 250)) "$(date '+%d/%b/%Y:%H:%M:%S %z')" "$p" "$s" $((RANDOM % 20000)) "$rt" >> "$dir/access.log"

  printf '{"time":"%s","level":"%s","msg":"%s","order_id":%d,"duration_ms":%d}\n' \
    "$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ)" \
    "$( [ $((i % 15)) -eq 0 ] && echo error || echo info )" \
    "$( [ $((i % 15)) -eq 0 ] && echo 'payment gateway timeout' || echo 'order processed' )" \
    $((1000 + i)) $((RANDOM % 400)) >> "$dir/app.log"

  if [ $((i % 20)) -eq 0 ]; then
    {
      printf '[%s UTC] PHP Fatal error:  Uncaught PDOException: SQLSTATE[HY000] [2002] Connection refused in /var/www/html/db.php on line 42\n' "$(date -u '+%d-%b-%Y %H:%M:%S')"
      printf 'Stack trace:\n#0 /var/www/html/db.php(42): PDO->__construct()\n#1 /var/www/html/index.php(7): connect()\n#2 {main}\n'
    } >> "$dir/php_errors.log"
  elif [ $((i % 7)) -eq 0 ]; then
    printf '[%s UTC] PHP Warning:  Undefined array key "id" in /var/www/html/product.php on line 18\n' "$(date -u '+%d-%b-%Y %H:%M:%S')" >> "$dir/php_errors.log"
  fi
  sleep 0.5
done
