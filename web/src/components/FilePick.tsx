import { useRef, useState } from 'react'
import { Upload } from 'lucide-react'
import { formatBytes } from '../lib/format'

/** File input with drag and drop. */
export function FilePick({ accept, file, onFile, icon, label }: { accept: string; file: File | null; onFile: (f: File | null) => void; icon: React.ReactNode; label: string }) {
  const ref = useRef<HTMLInputElement>(null)
  const [drag, setDrag] = useState(false)
  return (
    <div
      className={`dropzone ${drag ? 'dropzone-on' : ''}`}
      onDragOver={(e) => {
        e.preventDefault()
        setDrag(true)
      }}
      onDragLeave={() => setDrag(false)}
      onDrop={(e) => {
        e.preventDefault()
        setDrag(false)
        onFile(e.dataTransfer.files[0] ?? null)
      }}
    >
      <input ref={ref} type="file" accept={accept} hidden onChange={(e) => onFile(e.target.files?.[0] ?? null)} />
      {icon}
      {file ? (
        <span>
          <strong>{file.name}</strong> <span className="muted">({formatBytes(file.size)})</span>
        </span>
      ) : (
        <span className="muted">Drop a file here or</span>
      )}
      <button type="button" className="btn btn-sm" onClick={() => ref.current?.click()}>
        <Upload size={14} /> {file ? 'Choose another' : label}
      </button>
    </div>
  )
}
