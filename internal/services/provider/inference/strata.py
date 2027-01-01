# Strata's own launcher fetches the newest engine and refuses several requests at once.
# This starts its server on the image's engine instead, with the settings in the
# environment: "serve", or "prepare" for the files MTP drafts with.
import glob, json, os, shutil, subprocess, sys

APP, DATA = "/opt/strata", "/data"
os.chdir(APP + "/terminal")  # where the image's Python modules and tools are


def fail(why):
    try:
        with open("/dev/termination-log", "w") as f:  # the HearthService's status shows it
            f.write(why)
    except OSError:
        pass
    sys.exit(why)


def mtp():
    from strata_control import qwen4_family as q

    return f"{DATA}/hearthrack/mtp-q4_0-{q.HF_REVISION}", f"https://huggingface.co/{q.MTP_REPO}/resolve/{q.HF_REVISION}/"


def prepare():
    out, repo = mtp()
    work = out + ".work"
    made, gguf = work + "/made", work + "/mtp.gguf"
    if not os.path.isdir(out):
        shutil.rmtree(made, ignore_errors=True)
        os.makedirs(work, exist_ok=True)
        for step in (
            ["mtp_fetch.py", "fetch", "--out", work, "--repo", repo],
            ["mtp_pack.py", "--src", work, "--experts", "q4_0", "--out", gguf],
            ["mtp_rt.py", "--gguf", gguf, "--out", made],
        ):
            code = subprocess.run([sys.executable, "tools/" + step[0], *step[1:]]).returncode
            if code:
                fail(f"MTP could not be prepared: {step[0]} exited with code {code}, see the log of this container")
        shutil.copyfile("data/draft_vocab_fr.bin", made + "/draft_vocab.bin")
        os.sync()
        os.rename(made, out)  # whole, or not there
    shutil.rmtree(work, ignore_errors=True)


def config(env):
    name = f"{env['FAMILY']}-{env['MODEL']}".lower()
    try:
        with open(f"{DATA}/install/strata-{name}.json", encoding="utf-8-sig") as f:
            cfg = json.load(f)
    except FileNotFoundError:
        fail(f"{name} is not on this volume yet: start it once without parallel, mtp, prefill and "
             "conversationCacheMiB, for Strata to download and convert it")
    engines = glob.glob(APP + "/components/shapes/q4_lite/engine/*/strata")
    if len(engines) != 1:
        fail(f"this image has {len(engines)} engines for {name}, not one")
    args = cfg["args"]

    def option(flag, value):
        if flag in args:
            args[args.index(flag) + 1] = value
        else:
            args.extend([flag, value])

    cfg["exe"] = engines[0]
    for saved in ("args_written", "state_epoch", "qwen4_mtp", "qwen4_mtp_mode", "qwen4_mtp_spec"):
        cfg.pop(saved, None)
    option("--max-context", env["CONTEXT"])
    if env["VISION"] == "on":
        if not cfg.get("vision"):
            fail(f"{name} was prepared on this volume without vision: start it once with it, and without "
                 "parallel, mtp, prefill and conversationCacheMiB")
        if not os.path.isfile(cfg["vision"]["mmproj"]):  # or it would serve without vision
            fail(f"vision needs {cfg['vision']['mmproj']}, which is not on this volume")
        cfg["vision"]["exe"] = os.path.dirname(engines[0]) + "/strata-vision"
    else:
        cfg.pop("vision", None)
        args[:] = [a for a in args if a != "--vision"]
    if env["PREFILL"] != "0":
        option("--prefill", env["PREFILL"])
    if env["CONVERSATION_CACHE_MIB"] != "0":
        option("--conversation-cache-mib", env["CONVERSATION_CACHE_MIB"])
        option("--conversation-cache-min-tokens", "1024")
    cfg["parallel"] = int(env["PARALLEL"])
    cfg["drafting"] = "off"
    if env["MTP"] == "on":
        files, _ = mtp()
        # Strata itself would start without it, and say so in its log only.
        for file in ("dense.bin", "dense.txt", "experts.bin", "experts.txt", "draft_vocab.bin"):
            if not os.path.isfile(f"{files}/{file}"):
                fail(f"MTP is not prepared: {files}/{file} is missing. Remove {files} to have it made again")
        cfg.update(drafting="mtp", qwen4_mtp=files, qwen4_mtp_mode="on", qwen4_mtp_spec=3)
        if cfg["parallel"] > 1:
            args.append("--batch-mtp")
    return cfg


def serve():
    with open("/tmp/strata.json", "w") as f:
        json.dump(config(os.environ), f, indent=1)
    os.environ["STRATA_API_KEY"] = os.environ.pop("API_KEY")  # the name the server knows it by
    os.environ["STRATA_NO_PRESET"] = "1"  # no tuning saved on the volume over these settings
    os.execv(sys.executable, [sys.executable, "-m", "serve.server", "--engine", "strata", "--config", "/tmp/strata.json",
                              "--host", "0.0.0.0", "--port", os.environ["PORT"]])


{"prepare": prepare, "serve": serve}[sys.argv[1]]()
