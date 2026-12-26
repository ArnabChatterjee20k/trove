import { useEffect, useRef, useState } from "react";
import { fileAddress } from "./api";
import type { File } from "./Files";

/** Shows a picture or plays a video or sound over the page. */
export function Viewer({ file, onClose }: { file: File; onClose: () => void }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [broken, setBroken] = useState(false);

  useEffect(() => {
    const shown = dialog.current;
    shown?.showModal();
    return () => {
      // Without this a browser can go on loading a video that is gone.
      const player = shown?.querySelector<HTMLMediaElement>("video, audio");
      player?.removeAttribute("src");
      player?.load();
    };
  }, []);

  const shared = {
    src: `${fileAddress(file)}/preview?v=${encodeURIComponent(file.modified)}`,
    onError: () => setBroken(true),
  };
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
      {!broken && file.preview === "image" && <img alt="" {...shared} />}
      {!broken && file.preview === "video" && (
        <video controls autoPlay playsInline {...shared} />
      )}
      {!broken && file.preview === "audio" && (
        <audio controls autoPlay {...shared} />
      )}
    </dialog>
  );
}
