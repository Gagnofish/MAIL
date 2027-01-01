"""Measure the loopback reader with an in-memory synthetic full-size photo."""
import json
import os
import shutil
import statistics
import struct
import subprocess
import sys
from urllib.parse import urlsplit

from playwright.sync_api import sync_playwright


def trial(browser, binary):
    host = subprocess.Popen([binary, "-test.run=^TestPhotoTiming$"],
                            env=dict(os.environ, MAIL_TIMING="1"),
                            stdin=subprocess.PIPE, stdout=subprocess.PIPE)
    p = browser.new_page()
    p.set_default_timeout(6000)
    errors = []
    p.on("pageerror", lambda e: errors.append(str(e)))
    try:
        msg = b'{"op":"openWeb"}'
        host.stdin.write(struct.pack("<I", len(msg)) + msg)
        host.stdin.flush()
        size, = struct.unpack("<I", host.stdout.read(4))
        assert 0 < size < 512
        url = json.loads(host.stdout.read(size))["url"]
        assert urlsplit(url).hostname == "127.0.0.1"
        p.goto(url)
        p.wait_for_selector(".openRow")
        result = p.evaluate("""async () => {
          const t=performance.now();
          document.querySelector(".openRow").click();
          async function until(ok) {
            while(!ok()){
              if (performance.now()-t>6500) throw Error("reader timeout");
              await new Promise(requestAnimationFrame);
            }
            return Math.round(performance.now()-t);
          }
          const text=await until(()=>{
            const title=currentView?.surface?.querySelector("h2");
            return title && title.innerText==="Picture test" && title.offsetHeight>0;
          });
          const done=await until(()=>{
            const img=currentView.surface.querySelector("img");
            return img?.naturalWidth===1536 && img.naturalHeight===1024 && img.offsetWidth>0;
          });
          const img=currentView.surface.querySelector("img");
          if(Math.abs(img.offsetWidth/img.offsetHeight-1.5)>.01 || currentView.failed.size)
            throw Error("distorted image");
          const ctx=document.createElement("canvas").getContext("2d");
          ctx.drawImage(img,0,0);
          const px=ctx.getImageData(0,0,1,1).data;
          if(px[2]!==175 || px[3]!==255) throw Error("incorrect image");
          const bytes=performance.getEntriesByType("resource")
            .filter(e=>e.startTime>=t && e.name===location.origin+"/api")
            .reduce((size,e)=>size+e.decodedBodySize,0);
          return [text,done,bytes];
        }""")
        assert not errors, errors
        return result
    finally:
        p.close()
        host.stdin.close()
        assert host.wait(timeout=6) == 0


if __name__ == "__main__":
    with sync_playwright() as pw:
        b = pw.chromium.launch(executable_path=shutil.which("chromium"), headless=True)
        results = {key: [] for key in sys.argv[1:]}
        print("click to text (ms), click to photo (ms), local API payloads (bytes)")
        for i in range(int(os.getenv("TRIALS", "8"))):
            for binary in (reversed(results) if i % 2 else results):
                data = trial(b, binary)
                results[binary].append(data)
                print(binary, data, flush=True)
        for binary, rows in results.items():
            print("median", binary, list(map(statistics.median, zip(*rows))))
        b.close()
