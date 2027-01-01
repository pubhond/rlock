# 📥 Downloads and datasets

```
rlock download -to datasets https://example.org/set.zip
rlock download -pc -to data/my-set -list files.txt
rlock download https://example.org/set.zip              # into downloads_dir/<project>
```

Off until `"features": {"downloads": true}`.

Downloads take turns, so that they do not fight over the internet line, and share one speed limit: `-rate 700k`, or `"download_rate": "700k"` in `config.json`. `rlock status` shows them under `downloads`. A download that has had its turn for 15 minutes lets the others go first and then continues where it stopped.

- **A file gets its name when it is complete.** Until then it ends in `.part`. rlock compares the size with what the server says, and the checksum if you give one. It refuses a web page where a file was expected, such as a login page.
- **A broken connection is not a failure.** rlock tries again and resumes. It starts over when the file on the server changed in the meantime. Run the same command again after an interruption: complete files are skipped, and an existing file that differs is left alone and reported.
- **Downloads stay in their folder.** rlock does not follow a link that leads out of the folder, or out of the cache that holds it, because a job can put links in a cache. A link where rlock writes one of its own files is removed.
- **`-list`** reads one download per line: the address, then optionally a name, `sha256=...` and `size=...`. `-parallel` files (4) go at the same time within the speed limit.
- **`-pc`** downloads on the PC, while the turn is kept here. The folder starts with the name of a cache in `worker.json`, so `data/my-set` is what a job with `-cache-mounts data` sees as `/cache/data/my-set`. When the connection to the PC drops, the download pauses until it is back. A download that waits goes first in the meantime, and this one joins the queue again when the PC answers.
- **`.rlock-downloads.txt`** in the folder lists the checksum, size, name and address of every file, without the part of the address behind `?`.

It does not log in anywhere, and one large file uses one connection. Exit code `1` means that at least one file is missing.

## Dataset library

```
rlock datasets                      # what is there
rlock datasets wikitext-103            # one dataset with its files
rlock datasets -pc                  # the PC's library, when this machine has one too
rlock download -dataset wikitext-103 -about "Text of Wikipedia articles" -licence "CC BY-SA 3.0" -list files.txt
```

One folder for public data that several projects or agents use. Turn it on with `"features": {"downloads": true, "datasets": true}` where you type the commands, and name the folder with [`datasets_dir`](optional-parts.md#folders) on the machine that keeps it. `download -dataset` adds to the library of this machine, or to the PC's when this one has none or with `-pc`. Every job with `-image` on the keeping machine sees it in `/datasets` (`$RLOCK_DATASETS`), read-only, so that no job can change it for the others. Without containers, rlock shows the real paths.

- Each dataset has a folder and a `dataset.json` with what it is, its licence, sources, size and who added it. A new one needs `-about` and `-licence`.
- Its state is `ready` only when every file of the last download is complete, else `downloading` or `incomplete`. Run the same download again to finish it.
- A file that the library already has, from the same address, is not downloaded into another dataset. rlock says where it is. With `sha256=` or `size=` it counts only when it has those. An address with `?` counts only with its `sha256`, because the list keeps nothing behind `?`.
- Is the file already on that machine? Copy it into `<library>/<name>/` and run the download with its `sha256`. rlock then only checks and describes it. Do the same after you replace a file in the library by hand: other datasets go by the checksum in `.rlock-downloads.txt`.

---

[🏠 rlock](../README.md) · [🧩 Optional parts](optional-parts.md) · [📦 Container jobs](jobs.md)
