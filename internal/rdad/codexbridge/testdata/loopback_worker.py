"""Run one synthetic edit job through a disposable Codex CLI and a loopback provider."""

import hashlib
import http.server
import json
from pathlib import Path
import secrets
import ssl
import subprocess
import sys
import tempfile
import threading
import time


CLI = Path("/mnt/data/codex")
USAGE = {"inputTokens": 112, "outputTokens": 23, "cachedInputTokens": 7}


def digest(raw):
    return hashlib.sha256(raw).hexdigest()


def encode(obj):
    return json.dumps(obj, ensure_ascii=False, separators=(",", ":"))


def require(condition, message):
    if not condition:
        raise ValueError(message)


def tls_files(root):
    def openssl(*args):
        subprocess.run(["/usr/bin/openssl", *args], cwd=root, check=True,
                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=20)

    (root / "ca.cnf").write_text(
        "[req]\ndistinguished_name=dn\nx509_extensions=ca\nprompt=no\n"
        "[dn]\nCN=Synthetic fixture CA\n[ca]\nbasicConstraints=critical,CA:TRUE\n"
        "keyUsage=critical,keyCertSign,cRLSign\nsubjectKeyIdentifier=hash\n")
    (root / "leaf.cnf").write_text(
        "basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature,keyEncipherment\n"
        "extendedKeyUsage=serverAuth\nsubjectAltName=IP:127.0.0.1\n")
    openssl("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
            "-config", "ca.cnf", "-keyout", "ca.key", "-out", "ca.pem")
    openssl("req", "-new", "-newkey", "rsa:2048", "-nodes", "-subj", "/CN=127.0.0.1",
            "-keyout", "leaf.key", "-out", "leaf.csr")
    openssl("x509", "-req", "-in", "leaf.csr", "-CA", "ca.pem", "-CAkey", "ca.key",
            "-CAcreateserial", "-days", "1", "-extfile", "leaf.cnf", "-out", "leaf.pem")


def make_stream(response_id, model, answer):
    item = {"id": "msg_" + secrets.token_hex(12), "type": "message",
            "role": "assistant", "status": "in_progress", "content": []}
    response = {"id": response_id, "object": "response", "created_at": int(time.time()),
                "model": model, "status": "in_progress", "output": []}
    events = []

    def event(kind, **fields):
        payload = {"type": kind, "sequence_number": len(events), **fields}
        events.append("event: " + kind + "\ndata: " + encode(payload) + "\n\n")

    event("response.created", response=response)
    event("response.output_item.added", output_index=0, item=item)
    part = {"type": "output_text", "text": "", "annotations": []}
    index = {"item_id": item["id"], "output_index": 0, "content_index": 0}
    event("response.content_part.added", **index, part=part)
    event("response.output_text.delta", **index, delta=answer)
    event("response.output_text.done", **index, text=answer)
    part["text"] = answer
    event("response.content_part.done", **index, part=part)
    item.update(status="completed", content=[part])
    event("response.output_item.done", output_index=0, item=item)
    response.update(status="completed", output=[item], usage={
        "input_tokens": USAGE["inputTokens"], "output_tokens": USAGE["outputTokens"],
        "total_tokens": USAGE["inputTokens"] + USAGE["outputTokens"],
        "input_tokens_details": {"cached_tokens": USAGE["cachedInputTokens"]},
        "output_tokens_details": {"reasoning_tokens": 0}})
    event("response.completed", response=response)
    return "".join(events).encode()


def write_witness(job_hash, source, observation):
    # The controller-side witness reads these producer records separately
    # from the worker's stdout, which is the transport seen by the receiver.
    path = Path("/mnt/data") / (source + "-" + job_hash + ".json")
    with path.open("x") as f:
        f.write(encode(observation))

def run(raw):
    job_hash = digest(raw)
    request = json.loads(raw)["request"]
    execution_id, edits = request["execution_id"], request["edits"]
    require(isinstance(execution_id, str) and execution_id and isinstance(edits, list),
            "invalid synthetic job")
    expected = []
    for edit in edits:
        path, instruction = edit["path"], edit["content"]
        require(isinstance(path, str) and isinstance(instruction, str)
                and instruction.startswith("uppercase: "), "unsupported synthetic edit")
        expected.append({"path": path, "content": instruction[len("uppercase: "):].upper() + "\n"})
    answer = encode({"edits": expected})
    response_id = "resp_" + secrets.token_hex(16)
    requests = []
    failures = []

    class Handler(http.server.BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_POST(self):
            requests.append(None)
            try:
                require(len(requests) == 1 and self.path == "/v1/responses",
                        "unexpected provider request count or path")
                size = int(self.headers.get("Content-Length", "0"))
                require(0 < size <= 16 * 1024 * 1024, "unexpected provider body size")
                body = self.rfile.read(size)
                payload = json.loads(body)
                require(payload.get("stream") is True and payload.get("store") is False,
                        "expected an unstored streaming request")
                texts = [part.get("text") for msg in payload.get("input", [])
                         if isinstance(msg, dict) and msg.get("role") == "user"
                         for part in msg.get("content", []) if isinstance(part, dict)
                         and part.get("type") == "input_text"]
                bound = [json.JSONDecoder().raw_decode(value.split("\nARUN_JOB ", 1)[1])[0]
                         for value in texts if isinstance(value, str) and "\nARUN_JOB " in value]
                require(len(bound) == 1 and bound[0]["jobSHA256"] == job_hash
                        and bound[0]["executionID"] == execution_id and bound[0]["edits"] == edits
                        and len(bound[0]["nonce"]) == 32, "provider received a different job")
                requests[0] = digest(body)
                stream = make_stream(response_id, payload["model"], answer)
                write_witness(job_hash, "provider", {
                    "jobSHA256": job_hash, "requestSHA256": requests[0],
                    "responseID": response_id, "usage": USAGE, "model": payload["model"],
                    "stream": payload["stream"], "store": payload["store"],
                    "requests": len(requests), "responseBytesSHA256": digest(stream)})
            except (ValueError, TypeError, KeyError) as exc:
                failures.append(str(exc) if isinstance(exc, ValueError) and type(exc) is ValueError
                                else "invalid provider request format")
                self.send_error(400, "Synthetic request rejected")
                return
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(stream)))
            self.send_header("x-request-id", response_id)
            self.end_headers()
            self.wfile.write(stream)

    with tempfile.TemporaryDirectory(prefix="codex-synthetic-") as dirname:
        root = Path(dirname)
        tls_files(root)
        with http.server.HTTPServer(("127.0.0.1", 0), Handler) as server:
            tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
            tls.load_cert_chain(root / "leaf.pem", root / "leaf.key")
            server.socket = tls.wrap_socket(server.socket, server_side=True)
            port = server.server_address[1]
            thread = threading.Thread(target=server.serve_forever, daemon=True)
            thread.start()
            try:
                worker = Path(__file__).resolve().parent / "cli_worker.py"
                result = subprocess.run([sys.executable, worker, "--binary", CLI,
                                         "--ca", root / "ca.pem", "--port", str(port)],
                                        input=raw, capture_output=True, timeout=103)
            finally:
                server.shutdown()
                thread.join()
            require(not failures, failures[0] if failures else "")
            require(result.returncode == 0, "worker failed: " + result.stderr.decode(errors="replace")[:250])
    require(len(requests) == 1 and requests[0], "expected one accepted provider request")
    actual = json.loads(result.stdout)
    require(actual["edits"] == expected and actual["jobSHA256"] == job_hash
            and actual["executionID"] == execution_id, "unexpected worker result")
    require(actual["usage"] == USAGE, "worker usage differs from provider")
    write_witness(job_hash, "cli", {k: actual[k] for k in (
        "jobSHA256", "cliOutputSHA256", "turnCompleted", "finalMessageSHA256", "exit", "cliSHA256")})
    actual.update(providerUsage=USAGE, providerRequests=len(requests), responseID=response_id,
                  providerRequestSHA256=requests[0])
    return actual


if __name__ == "__main__":
    try:
        job = sys.stdin.buffer.read(16 * 1024 * 1024 + 1)
        require(len(job) <= 16 * 1024 * 1024, "job exceeds limit")
        print(encode(run(job)))
    except (OSError, ValueError, TypeError, KeyError, subprocess.SubprocessError) as error:
        diagnostic = str(error) if type(error) is ValueError else type(error).__name__
        print("Synthetic Codex fixture failed: " + diagnostic, file=sys.stderr)
        sys.exit(1)
