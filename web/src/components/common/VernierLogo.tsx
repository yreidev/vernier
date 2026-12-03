import type { ImgHTMLAttributes } from "react";

export interface VernierLogoProps
  extends Omit<ImgHTMLAttributes<HTMLImageElement>, "src" | "alt"> {
  /** Optional accessible label; decorative by default */
  label?: string;
}

/**
 * Vernier (游标) non-skeuomorphic Flat-Plus geometric mark:
 * Capital 'V' + negative-space optical crosshair / AI calibration star.
 */
export function VernierLogo({
  className = "size-8",
  label,
  ...rest
}: VernierLogoProps) {
  return (
    <picture className="contents">
      <source srcSet="/logo.webp?v=2" type="image/webp" />
      <img
        src="/logo.png?v=2"
        alt={label ?? ""}
        aria-hidden={label ? undefined : true}
        draggable={false}
        decoding="async"
        className={`inline-block shrink-0 select-none object-contain ${className}`}
        {...rest}
      />
    </picture>
  );
}
