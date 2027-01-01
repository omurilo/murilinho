#!/bin/bash
# O duplo clique no Finder abre este arquivo. O trabalho fica no instalar.sh.
exec /bin/bash "$(cd "$(dirname "$0")" && pwd -P)/instalar.sh"
