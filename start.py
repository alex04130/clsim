"""Build the current simulator before enumerating or running policies."""

import os
import subprocess
import sys
from pathlib import Path

import study


def main():
    os.chdir(Path(__file__).resolve().parent)
    options = study.parse_args()
    exe = Path("clsim.exe" if os.name == "nt" else "clsim").resolve()
    subprocess.run(["go", "build", "-buildvcs=false", "-o", str(exe), "."], check=True)
    if options.preset == "check":
        subprocess.run(["go", "test", "./..."], check=True)
        subprocess.run([str(exe), "check"], check=True)
        subprocess.run([sys.executable, "data_test.py"], check=True)
        return
    try:
        study.run(options, exe)
    except ValueError as exc:
        sys.exit(str(exc))


if __name__ == "__main__":
    main()
