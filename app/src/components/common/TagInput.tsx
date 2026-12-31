import { useRef, type KeyboardEvent } from 'react';

export interface TagInputProps {
  values: string[];
  input: string;
  onInputChange: (value: string) => void;
  onAdd: (value: string) => void;
  onRemove: (value: string) => void;
  placeholder: string;
  ariaLabel: string;
  listAriaLabel?: string;
  chipClass?: string;
  removeLabelPrefix: string;
  maxLength?: number;
  maxCount?: number;
  capPlaceholder?: string;
}

/**
 * Compact chip list + single-line input. Enter adds a tag (IME guarded);
 * once `maxCount` is reached the input disables itself.
 */
export function TagInput({
  values,
  input,
  onInputChange,
  onAdd,
  onRemove,
  placeholder,
  ariaLabel,
  listAriaLabel,
  chipClass = '',
  removeLabelPrefix,
  maxLength,
  maxCount,
  capPlaceholder = '已达上限',
}: TagInputProps) {
  const composingRef = useRef(false);
  const atCap = typeof maxCount === 'number' && values.length >= maxCount;

  const commit = (): void => {
    const value = input.trim();
    if (!value) return;
    onAdd(value);
  };

  const handleKeyDown = (event: KeyboardEvent<HTMLInputElement>): void => {
    if (composingRef.current || event.nativeEvent.isComposing || event.keyCode === 229) return;
    if (event.key === 'Enter') {
      event.preventDefault();
      commit();
    }
  };

  return (
    <div className="qq-keyword-editor">
      {values.length > 0 ? (
        <div className={`qq-chips qq-chips--keywords${chipClass ? ` ${chipClass}` : ''}`} aria-label={listAriaLabel ?? ariaLabel}>
          {values.map((value) => (
            <span
              key={value}
              className={`qq-chip is-bumping${chipClass ? ` ${chipClass}` : ''}`}
              data-tag={value}
              data-chip-enter="true"
              style={{ display: 'inline-flex', transformOrigin: 'center bottom' }}
            >
              <span className="qq-chip__name" title={value}>
                {value}
              </span>
              <button
                type="button"
                className="qq-chip__remove"
                aria-label={`${removeLabelPrefix}${value}`}
                title={`${removeLabelPrefix}${value}`}
                onClick={() => onRemove(value)}
              >
                ×
              </button>
            </span>
          ))}
        </div>
      ) : null}
      <input
        className="qq-input qq-keyword-input"
        type="text"
        value={input}
        disabled={atCap}
        onChange={(event) => {
          const next = event.target.value;
          onInputChange(
            typeof maxLength === 'number' && maxLength > 0
              ? Array.from(next).slice(0, maxLength).join('')
              : next,
          );
        }}
        onKeyDown={handleKeyDown}
        onCompositionStart={() => {
          composingRef.current = true;
        }}
        onCompositionEnd={() => {
          composingRef.current = false;
        }}
        placeholder={atCap ? capPlaceholder : placeholder}
        aria-label={ariaLabel}
        maxLength={maxLength}
        onFocus={(event) => {
          // Native maxlength counts UTF-16 code units and would cut emoji short;
          // onChange enforces the Unicode code-point limit instead.
          if (typeof maxLength === 'number' && maxLength > 0) {
            event.currentTarget.removeAttribute('maxlength');
          }
        }}
        onBlur={(event) => {
          if (typeof maxLength === 'number' && maxLength > 0) {
            event.currentTarget.setAttribute('maxlength', String(maxLength));
          }
        }}
        autoComplete="off"
        spellCheck={false}
      />
    </div>
  );
}

export default TagInput;
