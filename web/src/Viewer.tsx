import { useEffect, useRef, useState } from "react";
import { fileAddress } from "./api";
import type { File } from "./Files";

/** Shows a picture or plays a video or sound over the page. */
export function Viewer({ file, onClose }: { file: File; onClose: () => void }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [broken, setBroken] = useState(false);

  const src = `${fileAddress(file)}/preview?v=${encodeURIComponent(file.modified)}`;

  useEffect(() => {
    dialog.current?.showModal();
    const shown = dialog.current?.querySelector<
      HTMLImageElement | HTMLMediaElement
    >("img, video, audio");
    if (!shown) return;
    shown.src = src;
    return () => {
      // Without this a browser goes on loading what is no longer there, and a
      // few of those keep everything else waiting.
      shown.removeAttribute("src");
      if (shown instanceof HTMLMediaElement) shown.load();
    };
  }, [src]);

  const showProblem = () => setBroken(true);
  return (
    <dialog
      ref={dialog}
      className="viewer"
      aria-label={file.name}
      onClose={onClose}
    >
      <div>
        <strong>{file.name}</strong>
        <a className="button" href={`${fileAddress(file)}/content`} download>
          Download
        </a>
        <button type="button" onClick={onClose}>
          Close
        </button>
      </div>
      {broken && (
        <p role="alert">
          This browser can't show the file. Try downloading it.
        </p>
      )}
      {!broken && file.preview === "image" && (
        <img alt="" onError={showProblem} />
      )}
      {!broken && file.preview === "video" && (
        // biome-ignore lint/a11y/useMediaCaption: the owner's own files have none
        <video controls autoPlay playsInline onError={showProblem} />
      )}
      {!broken && file.preview === "audio" && (
        // biome-ignore lint/a11y/useMediaCaption: the owner's own files have none
        <audio controls autoPlay onError={showProblem} />
      )}
    </dialog>
  );
}
