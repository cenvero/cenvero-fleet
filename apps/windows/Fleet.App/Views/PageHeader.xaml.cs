// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using System.Runtime.CompilerServices;
using Microsoft.UI.Xaml.Markup;

namespace Fleet.App.Views;

/// <summary>The top of every page: one sentence that says how things are, and what can be done.</summary>
[ContentProperty(Name = nameof(Actions))]
public sealed partial class PageHeader : UserControl, INotifyPropertyChanged
{
    public event PropertyChangedEventHandler? PropertyChanged;

    public PageHeader() => InitializeComponent();

    public string Title { get; set { field = value; Tell(); } } = "";
    public string Subtitle { get; set { field = value; Tell(); } } = "";
    public UIElement? Actions { get; set { field = value; Tell(); } }

    public void Say((string Title, string More) words) => (Title, Subtitle) = words;

    private void Tell([CallerMemberName] string name = "") => PropertyChanged?.Invoke(this, new PropertyChangedEventArgs(name));
}
