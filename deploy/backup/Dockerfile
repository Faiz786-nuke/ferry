FROM postgres:17-alpine
# gosu comes with the base image, isn't used here and has known vulnerabilities.
RUN apk upgrade --no-cache && apk add --no-cache age && rm -f /usr/local/bin/gosu
COPY ferry-backup.sh /usr/local/bin/ferry-backup
USER postgres
ENTRYPOINT ["ferry-backup"]
