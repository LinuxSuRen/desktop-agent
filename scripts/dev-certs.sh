#!/bin/sh
# Development only. Never mount the CA private key into a service.
set -eu
umask 077
mkdir certs
cd certs
openssl req -new -x509 -newkey rsa:3072 -nodes -days 30 -subj '/CN=Desktop Agent development CA' -keyout ca.key -out ca.pem -addext 'basicConstraints=critical,CA:TRUE' -addext 'keyUsage=critical,keyCertSign,cRLSign'
for name in desktop face mcp; do
  openssl req -new -newkey rsa:2048 -nodes -subj "/CN=$name" -keyout "$name.key" -out "$name.csr"
  if [ "$name" = desktop ]; then
    printf 'extendedKeyUsage=serverAuth\nsubjectAltName=DNS:desktop.local,DNS:localhost,DNS:host.docker.internal,IP:127.0.0.1\n' > "$name.ext"
  else
    printf 'extendedKeyUsage=clientAuth\n' > "$name.ext"
  fi
  openssl x509 -req -in "$name.csr" -CA ca.pem -CAkey ca.key -CAcreateserial -days 30 -extfile "$name.ext" -out "$name.pem"
done
