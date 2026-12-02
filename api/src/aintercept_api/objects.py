"""Where the drawer reads a call's raw member from (docs/PIPELINE.md §2.1, §6.2): the observers' raw
files, in a local directory (`make up`, tests) or an S3-compatible bucket. One ranged GET per call.
The MCP tools (mcp_server.py, docs/MCP.md) also list keys and read whole objects."""

import pathlib
from typing import TYPE_CHECKING, Protocol

import boto3
from botocore.config import Config

if TYPE_CHECKING:
    from types_boto3_s3 import S3Client
    from types_boto3_s3.type_defs import ListObjectsV2RequestTypeDef


class Source(Protocol):
    def get_range(self, key: str, offset: int, length: int) -> bytes:
        """length bytes of the object from offset (one ranged GET): a call's gzip member in its raw
        file (docs/PIPELINE.md §2.1)."""
        ...

    def list_keys(self, prefix: str, after: str = "", limit: int = 1000) -> list[tuple[str, int]]:
        """Up to limit (key, size) pairs under prefix, in key order, after the key `after`."""
        ...

    def get(self, key: str) -> bytes:
        """The whole object."""
        ...


class LocalSource:
    """A directory laid out like the bucket (tests, a local stack)."""

    def __init__(self, root: pathlib.Path) -> None:
        self.root = pathlib.Path(root)

    def get_range(self, key: str, offset: int, length: int) -> bytes:
        with (self.root / key).open("rb") as f:
            f.seek(offset)
            return f.read(length)

    def list_keys(self, prefix: str, after: str = "", limit: int = 1000) -> list[tuple[str, int]]:
        base = self.root.resolve()
        out: list[tuple[str, int]] = []
        for p in sorted(base.rglob("*")):
            if not p.is_file():
                continue
            key = p.relative_to(base).as_posix()
            if key.startswith(prefix) and key > after:
                out.append((key, p.stat().st_size))
        return out[:limit]

    def get(self, key: str) -> bytes:
        path = (self.root / key).resolve()
        if not path.is_relative_to(self.root.resolve()):
            raise FileNotFoundError(key)
        return path.read_bytes()


class S3Source:
    """An S3 bucket, or an S3-compatible store at endpoint (path style), read with boto3. Credentials
    come from the AWS SDK's own chain (the environment, EKS Pod Identity, IRSA, ECS, instance
    metadata, profiles), unless access_key is given."""

    def __init__(
        self,
        bucket: str,
        region: str,
        *,
        endpoint: str | None = None,
        access_key: str | None = None,
        secret_key: str | None = None,
        session_token: str | None = None,
        timeout: float = 30.0,
    ) -> None:
        self.bucket = bucket
        self.client: S3Client = boto3.session.Session().client(
            "s3",
            region_name=region,
            endpoint_url=endpoint or None,
            aws_access_key_id=access_key or None,
            aws_secret_access_key=secret_key if access_key else None,
            aws_session_token=session_token if access_key else None,
            config=Config(
                connect_timeout=timeout,
                read_timeout=timeout,
                retries={"mode": "standard"},
                s3={"addressing_style": "path"} if endpoint else None,
            ),
        )

    def get_range(self, key: str, offset: int, length: int) -> bytes:
        r = self.client.get_object(Bucket=self.bucket, Key=key, Range=f"bytes={offset}-{offset + length - 1}")
        return r["Body"].read()

    def list_keys(self, prefix: str, after: str = "", limit: int = 1000) -> list[tuple[str, int]]:
        """ListObjectsV2, one page (at most 1000 keys)."""
        req: ListObjectsV2RequestTypeDef = {
            "Bucket": self.bucket,
            "Prefix": prefix,
            "MaxKeys": min(max(limit, 1), 1000),
        }
        if after:
            req["StartAfter"] = after
        r = self.client.list_objects_v2(**req)
        return [(o["Key"], o["Size"]) for o in r.get("Contents", [])]

    def get(self, key: str) -> bytes:
        return self.client.get_object(Bucket=self.bucket, Key=key)["Body"].read()
