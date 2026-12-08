export function BellIcon({ className, size = 16 }: { className?: string; size?: number }) {
  return (
    <svg
      className={className}
      width={size}
      height={size}
      viewBox="0 0 20 20"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.7"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <path d="M4.5 15.5h11l-1.4-2V9a4.1 4.1 0 0 0-8.2 0v4.5z" />
      <path d="M8.3 17.2a1.8 1.8 0 0 0 3.4 0" />
    </svg>
  );
}
