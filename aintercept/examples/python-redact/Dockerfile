# The Python example Interceptor (docs/BUILDING_AN_INTERCEPTOR.md). Build from
# the aintercept/ directory so the proto is in the context:
#   docker build -f examples/python-redact/Dockerfile -t my-interceptor aintercept/
# digest published 2026-11-24
FROM python:3.13.18-slim@sha256:7249d5587b78209a006dc4a3b5340678f84ea729239193aa559962cd8c1fce50
WORKDIR /app
RUN pip install --no-cache-dir grpcio==1.71.0 grpcio-tools==1.71.0 protobuf==5.29.3
COPY interceptor/v2/interceptor.proto proto/interceptor/v2/interceptor.proto
RUN python -m grpc_tools.protoc -I proto --python_out=. --grpc_python_out=. proto/interceptor/v2/interceptor.proto \
 && touch interceptor/__init__.py interceptor/v2/__init__.py
COPY examples/python-redact/server.py .
USER nobody
EXPOSE 9100
CMD ["python", "server.py"]
