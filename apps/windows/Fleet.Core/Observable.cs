// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Collections.ObjectModel;
using System.ComponentModel;
using System.Runtime.CompilerServices;

namespace Fleet.Core;

/// <summary>Something a page can watch.</summary>
public abstract class Observable : INotifyPropertyChanged
{
    public event PropertyChangedEventHandler? PropertyChanged;

    protected bool Set<T>(ref T place, T value, [CallerMemberName] string name = "")
    {
        if (EqualityComparer<T>.Default.Equals(place, value)) return false;
        place = value;
        Tell(name);
        return true;
    }

    protected void Tell(string name) => PropertyChanged?.Invoke(this, new PropertyChangedEventArgs(name));
}

public static class Lists
{
    /// <summary>
    /// Makes a shown list equal to another one with as few changes as possible,
    /// so that what stays keeps its place, its focus and its state.
    /// </summary>
    public static void Become<TShown, TNew, TKey>(this ObservableCollection<TShown> shown, IReadOnlyList<TNew> wanted, Func<TShown, TKey> key, Func<TNew, TKey> newKey, Func<TNew, TShown> create, Action<TShown, TNew> update) where TKey : notnull
    {
        var keep = wanted.Select(newKey).ToHashSet();
        for (var i = shown.Count - 1; i >= 0; i--) if (!keep.Contains(key(shown[i]))) shown.RemoveAt(i);
        for (var i = 0; i < wanted.Count; i++)
        {
            var name = newKey(wanted[i]);
            var at = i;
            while (at < shown.Count && !key(shown[at]).Equals(name)) at++;
            if (at == shown.Count) shown.Insert(i, create(wanted[i]));
            else
            {
                if (at != i) shown.Move(at, i);
                update(shown[i], wanted[i]);
            }
        }
        while (shown.Count > wanted.Count) shown.RemoveAt(shown.Count - 1);
    }
}
